'use strict';
/**
 * Preloaded into the Next.js server: `node --require ./server-hooks.cjs server.js`.
 *
 * It fixes two limits that make Next.js unsuitable as the data path for large
 * uploads, without changing anything for ordinary pages and API calls:
 *
 * 1. Upload streaming. Next's rewrite proxy copies request bodies into memory
 *    and silently truncates them at 10 MB; its route handlers expose the body
 *    as a push stream with no backpressure, so a fast client uploading to a
 *    slower backend makes Node buffer the whole file in RAM. So POST
 *    /api/v1/files (new file) and POST /api/v1/files/{id}/versions (new
 *    version) are intercepted here, below Next, and piped straight to the
 *    backend with ordinary Node stream backpressure: memory stays constant
 *    whatever the file size. The backend still performs all authentication,
 *    validation and quota enforcement; this only moves bytes.
 *
 * 2. Timeouts. Node aborts any request that takes longer than 300 s to arrive
 *    (server.requestTimeout), which would cap upload time (a 2 GB file at
 *    5 MB/s needs ~7 minutes). That fixed deadline is replaced by an idle
 *    timeout: a transfer may take as long as it likes while data keeps
 *    flowing, but a connection that goes silent is dropped.
 */
const http = require('node:http');

const IDLE_MS = Number(process.env.HTTP_IDLE_TIMEOUT_MS || 10 * 60 * 1000);
const BACKEND = (process.env.BACKEND_INTERNAL_URL || 'http://localhost:8080').replace(/\/$/, '');
const DRAIN_LIMIT = 16 * 1024 * 1024;

const UPLOAD_PATH = '/api/v1/files';
// A new version of an existing file is an upload too: POST /api/v1/files/{uuid}/versions.
const VERSION_UPLOAD = /^\/api\/v1\/files\/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\/versions$/;
const REQUEST_HEADERS = ['content-type', 'content-length', 'cookie', 'origin', 'user-agent', 'accept'];
const RESPONSE_HEADERS = ['content-type', 'content-length', 'cache-control', 'set-cookie', 'x-request-id'];

function pick(headers, names) {
  const out = {};
  for (const n of names) if (headers[n] !== undefined) out[n] = headers[n];
  return out;
}

function isUpload(req) {
  if (req.method !== 'POST' || !req.url) return false;
  const q = req.url.indexOf('?');
  const path = q === -1 ? req.url : req.url.slice(0, q);
  return path === UPLOAD_PATH || VERSION_UPLOAD.test(path);
}

function fail(res, status, code, message) {
  if (res.headersSent) {
    res.destroy();
    return;
  }
  const body = JSON.stringify({ error: { code, message } });
  res.writeHead(status, { 'content-type': 'application/json', 'content-length': Buffer.byteLength(body) });
  res.end(body);
}

function proxyUpload(req, res) {
  const target = new URL(BACKEND + req.url);
  let responded = false;
  let drained = 0;

  const up = http.request(
    {
      protocol: target.protocol,
      hostname: target.hostname,
      port: target.port,
      method: 'POST',
      path: target.pathname + target.search,
      headers: pick(req.headers, REQUEST_HEADERS),
      timeout: IDLE_MS,
    },
    (upRes) => {
      responded = true;
      res.writeHead(upRes.statusCode || 502, pick(upRes.headers, RESPONSE_HEADERS));
      upRes.pipe(res);
      // The backend may answer before reading everything (quota exceeded,
      // not signed in). Stop forwarding, and let the client finish a bounded
      // amount so it can read the answer instead of seeing a reset.
      req.unpipe(up);
      req.on('data', (chunk) => {
        drained += chunk.length;
        if (drained > DRAIN_LIMIT) req.destroy();
      });
    },
  );

  up.on('timeout', () => up.destroy(new Error('upstream idle timeout')));
  up.on('error', () => {
    if (!responded) fail(res, 502, 'upstream_unavailable', 'The upload could not be completed. Please try again.');
    // After an early answer the backend closing the socket is expected.
  });
  // Client went away mid-upload: abort the upstream so the backend cleans up.
  res.on('close', () => {
    if (!res.writableFinished) up.destroy();
  });
  req.on('error', () => up.destroy());

  req.pipe(up); // honours backpressure: reads from the client only as fast as the backend accepts
}

const createServer = http.createServer;
http.createServer = function patchedCreateServer(...args) {
  const i = args.findIndex((a) => typeof a === 'function');
  if (i !== -1) {
    const listener = args[i];
    args[i] = function hookedListener(req, res) {
      if (isUpload(req)) return proxyUpload(req, res);
      return listener.call(this, req, res);
    };
  }
  const server = createServer.apply(this, args);
  server.requestTimeout = 0; // no cap on total request time ...
  server.setTimeout(IDLE_MS); // ... but drop connections that go silent
  return server;
};

module.exports = { isUpload };
