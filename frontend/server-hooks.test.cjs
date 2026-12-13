'use strict';
// Run with: npm test   (node --test, no extra dependencies)
const test = require('node:test');
const assert = require('node:assert/strict');
const http = require('node:http');
const { once } = require('node:events');
const { setTimeout: sleep } = require('node:timers/promises');

const MiB = 1024 * 1024;

// The hook reads BACKEND_INTERNAL_URL when it is loaded, so the fake backend
// must exist first. `new http.Server` is not affected by the hook, which only
// wraps http.createServer.
let backendHandler = (req, res) => res.end('unset');
const backend = new http.Server((req, res) => backendHandler(req, res));
let proxy; // server built with the patched http.createServer
let nextCalls;

test.before(async () => {
  backend.listen(0, '127.0.0.1');
  await once(backend, 'listening');
  process.env.BACKEND_INTERNAL_URL = `http://127.0.0.1:${backend.address().port}`;
  process.env.HTTP_IDLE_TIMEOUT_MS = '700';
  require('./server-hooks.cjs'); // patches http.createServer

  nextCalls = [];
  // Stands in for Next.js: records requests that were NOT intercepted.
  proxy = http.createServer((req, res) => {
    nextCalls.push(`${req.method} ${req.url}`);
    res.end('from-next');
  });
  proxy.listen(0, '127.0.0.1');
  await once(proxy, 'listening');
});

test.after(() => {
  proxy.close();
  backend.close();
  proxy.closeAllConnections?.();
  backend.closeAllConnections?.();
});

function request(opts, body) {
  return new Promise((resolve, reject) => {
    const req = http.request({ host: '127.0.0.1', port: proxy.address().port, ...opts }, (res) => {
      const chunks = [];
      res.on('data', (c) => chunks.push(c));
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks).toString() }));
    });
    req.on('error', reject);
    if (body !== undefined) req.write(body);
    req.end();
  });
}

test('applies idle timeout and removes the 300 s total-request cap', () => {
  assert.equal(proxy.requestTimeout, 0);
  assert.equal(proxy.timeout, 700);
});

test('requests other than POST /api/v1/files are left to Next', async () => {
  nextCalls.length = 0;
  for (const [method, path] of [
    ['GET', '/api/v1/files'],
    ['POST', '/api/v1/folders'],
    ['POST', '/api/v1/files/abc/copy'],
    ['PATCH', '/api/v1/files/abc'],
    ['POST', '/api/v1/filesystem'],
    ['GET', '/files'],
  ]) {
    const r = await request({ method, path }, method === 'GET' ? undefined : '{}');
    assert.equal(r.body, 'from-next', `${method} ${path} should reach Next`);
  }
  assert.equal(nextCalls.length, 6);
});

test('POST /api/v1/files is proxied with query, headers, status and cookies intact', async () => {
  let seen;
  backendHandler = (req, res) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => {
      seen = { url: req.url, cookie: req.headers.cookie, ct: req.headers['content-type'], body: Buffer.concat(chunks).toString(), xfwd: req.headers['x-forwarded-for'], host: req.headers.host };
      res.writeHead(201, { 'content-type': 'application/json', 'set-cookie': 'a=b; HttpOnly', 'x-request-id': 'r1' });
      res.end('{"file":{"id":"x"}}');
    });
  };
  nextCalls.length = 0;
  const r = await request(
    { method: 'POST', path: '/api/v1/files?parent_id=p1&conflict=rename', headers: { cookie: 'pc_session=s', 'content-type': 'multipart/form-data; boundary=zz', origin: 'http://localhost:3000' } },
    'payload',
  );
  assert.equal(r.status, 201);
  assert.equal(r.body, '{"file":{"id":"x"}}');
  assert.deepEqual(r.headers['set-cookie'], ['a=b; HttpOnly']);
  assert.equal(r.headers['x-request-id'], 'r1');
  assert.equal(seen.url, '/api/v1/files?parent_id=p1&conflict=rename');
  assert.equal(seen.cookie, 'pc_session=s');
  assert.equal(seen.ct, 'multipart/form-data; boundary=zz');
  assert.equal(seen.body, 'payload');
  assert.equal(seen.xfwd, undefined, 'untrusted proxy headers must not be forwarded');
  assert.equal(nextCalls.length, 0, 'Next must never see the upload');
});

test('returns a JSON 502 when the backend is unreachable', async () => {
  const saved = backendHandler;
  const port = backend.address().port;
  backend.close();
  backend.closeAllConnections?.();
  await once(backend, 'close');
  const r = await request({ method: 'POST', path: '/api/v1/files', headers: { 'content-type': 'multipart/form-data; boundary=z' } }, 'x');
  assert.equal(r.status, 502);
  assert.equal(JSON.parse(r.body).error.code, 'upstream_unavailable');
  backend.listen(port, '127.0.0.1'); // restore for later tests
  await once(backend, 'listening');
  backendHandler = saved;
});

test('an early backend answer (e.g. 413) reaches a client that is still sending', async () => {
  // Like Go's net/http: answer immediately, then tolerate the rest of the body
  // instead of resetting the connection under the client.
  backendHandler = (req, res) => {
    res.writeHead(413, { 'content-type': 'application/json' });
    res.end('{"error":{"code":"quota_exceeded"}}');
    req.resume();
  };
  const result = await new Promise((resolve, reject) => {
    const req = http.request({ host: '127.0.0.1', port: proxy.address().port, method: 'POST', path: '/api/v1/files' }, (res) => {
      const chunks = [];
      res.on('data', (c) => chunks.push(c));
      res.on('end', () => resolve({ status: res.statusCode, body: Buffer.concat(chunks).toString() }));
    });
    req.on('error', reject);
    // 8 MiB, written in pieces after the backend already answered.
    let n = 0;
    (function write() {
      while (n < 8) {
        n++;
        if (!req.write(Buffer.alloc(MiB))) return req.once('drain', write);
      }
      req.end();
    })();
  });
  assert.equal(result.status, 413);
  assert.match(result.body, /quota_exceeded/);
});

test('client abort tears down the upstream request', async () => {
  let aborted;
  const closed = new Promise((r) => (aborted = r));
  backendHandler = (req) => {
    req.on('data', () => {});
    req.on('close', () => aborted(true));
  };
  const req = http.request({ host: '127.0.0.1', port: proxy.address().port, method: 'POST', path: '/api/v1/files', headers: { 'content-length': String(50 * MiB) } });
  req.on('error', () => {});
  req.write(Buffer.alloc(MiB));
  await sleep(100);
  req.destroy();
  assert.equal(await Promise.race([closed, sleep(3000).then(() => false)]), true, 'backend never noticed the abort');
});

test('uploads stream with constant memory (backpressure reaches the client)', async () => {
  // Backend consumes slowly (~64 KiB per 2 ms); the client sends as fast as the
  // proxy lets it. If the proxy buffered, RSS would grow toward the full size.
  const TOTAL = 256 * MiB;
  let received = 0;
  backendHandler = async (req, res) => {
    for await (const chunk of req) {
      received += chunk.length;
      await sleep(2);
    }
    res.writeHead(201, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ received }));
  };

  global.gc?.();
  const base = process.memoryUsage().rss;
  let peak = base;
  const sampler = setInterval(() => (peak = Math.max(peak, process.memoryUsage().rss)), 25);

  const r = await new Promise((resolve, reject) => {
    const req = http.request(
      { host: '127.0.0.1', port: proxy.address().port, method: 'POST', path: '/api/v1/files', headers: { 'content-length': String(TOTAL), 'content-type': 'application/octet-stream' } },
      (res) => {
        let b = '';
        res.on('data', (c) => (b += c));
        res.on('end', () => resolve({ status: res.statusCode, body: b }));
      },
    );
    req.on('error', reject);
    const chunk = Buffer.alloc(MiB, 7);
    let sent = 0;
    (function pump() {
      while (sent < TOTAL) {
        sent += MiB;
        if (!req.write(chunk)) return req.once('drain', pump);
      }
      req.end();
    })();
  });
  clearInterval(sampler);

  assert.equal(r.status, 201);
  assert.equal(JSON.parse(r.body).received, TOTAL, 'backend must receive every byte');
  const growthMiB = (peak - base) / MiB;
  console.log(`  uploaded ${TOTAL / MiB} MiB through the hook; process RSS grew ${growthMiB.toFixed(0)} MiB`);
  assert.ok(growthMiB < 100, `RSS grew ${growthMiB.toFixed(0)} MiB: the proxy is buffering the upload`);
});

test('POST /api/v1/files/{id}/versions is streamed to the backend, past the 10 MB proxy limit', async () => {
  const id = '0b5d2f4e-8c1a-4e7b-9a3d-6f1e2c3b4a59';
  let seen;
  backendHandler = (req, res) => {
    let n = 0;
    req.on('data', (c) => (n += c.length));
    req.on('end', () => {
      seen = { url: req.url, bytes: n, ct: req.headers['content-type'] };
      res.writeHead(201, { 'content-type': 'application/json' });
      res.end('{"version":{"version":2}}');
    });
  };
  nextCalls.length = 0;
  const big = Buffer.alloc(12 * MiB, 7); // larger than Next's 10 MB rewrite-proxy cap
  const r = await request(
    { method: 'POST', path: `/api/v1/files/${id}/versions`, headers: { 'content-type': 'multipart/form-data; boundary=zz', cookie: 'pc_session=s' } },
    big,
  );
  assert.equal(r.status, 201);
  assert.equal(seen.url, `/api/v1/files/${id}/versions`);
  assert.equal(seen.bytes, 12 * MiB, 'the whole body must arrive, not a truncated 10 MB');
  assert.equal(nextCalls.length, 0, 'Next must never see a version upload');
});

test('only the exact version-upload route is intercepted', async () => {
  const id = '0b5d2f4e-8c1a-4e7b-9a3d-6f1e2c3b4a59';
  nextCalls.length = 0;
  const cases = [
    ['GET', `/api/v1/files/${id}/versions`],
    ['POST', `/api/v1/files/${id}/versions/1/restore`],
    ['POST', `/api/v1/files/${id}/versions/`],
    ['POST', `/api/v1/files/${id}/versionsx`],
    ['POST', `/api/v1/files/not-a-uuid/versions`],
    ['POST', `/api/v1/files/${id}/shares`],
    ['POST', `/api/v1/public/shares/${'A'.repeat(43)}/unlock`],
  ];
  for (const [method, path] of cases) {
    const r = await request({ method, path }, method === 'GET' ? undefined : '{}');
    assert.equal(r.body, 'from-next', `${method} ${path} should reach Next`);
  }
  assert.equal(nextCalls.length, cases.length);
});
