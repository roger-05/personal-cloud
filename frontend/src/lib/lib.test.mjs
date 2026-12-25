import test from 'node:test';
import assert from 'node:assert/strict';
import { describeActivity, describeActor, activityIcon } from './activity.ts';
import { connectionLabel, connectionDetail, usagePercent } from './presence.ts';
import { formatRelative, formatBytes } from './format.ts';
import { describeAccess, candidates, maskKey } from './sharing.ts';
import { iconFor, categoryIcon, CATEGORY_LABELS } from './fileKinds.ts';

const entry = (event, item_name, detail = {}) => ({
  id: 1, event, file_id: null, folder_id: null, share_id: null, item_name, detail, created_at: '2026-01-01T00:00:00Z',
});

test('describeActivity covers every event the server can record', () => {
  // Kept in step with backend/internal/activity: an unknown event would show as raw text.
  const events = [
    'file.uploaded', 'file.downloaded', 'file.renamed', 'file.moved', 'file.copied', 'file.version_added',
    'file.version_restored', 'file.version_deleted', 'file.trashed', 'file.restored', 'file.deleted',
    'folder.created', 'folder.renamed', 'folder.moved', 'folder.trashed', 'folder.restored', 'folder.deleted',
    'share.created', 'share.updated', 'share.revoked', 'share.opened', 'share.downloaded', 'share.unlock_failed',
  ];
  for (const ev of events) {
    const text = describeActivity(entry(ev, 'a.txt'));
    assert.ok(!text.startsWith(`${ev} `), `${ev} has no human description: ${text}`);
    assert.ok(text.includes('a.txt'), `${ev} should name the item: ${text}`);
    assert.ok(activityIcon(ev), `${ev} needs an icon`);
  }
});

test('describeActivity uses event details', () => {
  assert.equal(describeActivity(entry('file.renamed', 'new.txt', { from: 'old.txt' })), 'Renamed “old.txt” to “new.txt”');
  assert.equal(describeActivity(entry('file.version_added', 'a.txt', { version: 3 })), 'Uploaded version 3 of “a.txt”');
  assert.equal(
    describeActivity(entry('file.version_restored', 'a.txt', { restored_from: 1, version: 4 })),
    'Restored version 1 of “a.txt” as version 4',
  );
  assert.equal(describeActivity(entry('file.downloaded', 'a.txt', { version: 2 })), 'Downloaded version 2 of “a.txt”');
  assert.match(describeActivity(entry('file.deleted', 'a.txt', { reason: 'trash_retention' })), /automatically/);
  assert.match(describeActivity(entry('share.unlock_failed', 'a.txt', { locked: true })), /locked/);
  assert.equal(describeActivity(entry('file.uploaded', '')), 'Uploaded “an item”');
});

test('describeActivity treats item names as text, never markup', () => {
  const text = describeActivity(entry('file.uploaded', '<img src=x onerror=alert(1)>'));
  assert.equal(text, 'Uploaded “<img src=x onerror=alert(1)>”'); // React escapes it when rendered
});

test('formatRelative', () => {
  const now = Date.parse('2026-06-10T12:00:00Z');
  const at = (ms) => new Date(now + ms).toISOString();
  assert.equal(formatRelative(at(3 * 86_400_000), now), 'in 3 days');
  assert.equal(formatRelative(at(-2 * 3_600_000), now), '2 hours ago');
  assert.equal(formatRelative(at(86_400_000 + 5), now), 'in 1 day');
  assert.equal(formatRelative(at(5 * 60_000), now), 'in 5 minutes');
  assert.equal(formatRelative(at(-10_000), now), 'just now');
  assert.equal(formatRelative(at(10_000), now), 'in under a minute');
  assert.equal(formatRelative('not a date', now), '—');
});

test('iconFor looks at extension as well as media type', () => {
  assert.equal(iconFor('application/zip', 'report.docx'), 'doc'); // a .docx sniffs as a zip
  assert.equal(iconFor('application/octet-stream', 'sheet.XLSX'), 'sheet');
  assert.equal(iconFor('application/pdf', 'a.pdf'), 'pdf');
  assert.equal(iconFor('', 'photo.PNG'), 'image');
  assert.equal(iconFor('', 'movie.mp4'), 'film');
  assert.equal(iconFor('', 'song.MP3'), 'music');
  assert.equal(iconFor('image/png', 'x.bin'), 'image');
  assert.equal(iconFor('application/zip', 'backup.zip'), 'archive');
  assert.equal(iconFor('application/octet-stream', 'noext'), 'file');
  assert.equal(iconFor('text/plain', '.hidden'), 'file');
});

test('every search category has a label and an icon', () => {
  for (const c of ['image', 'video', 'audio', 'pdf', 'document', 'spreadsheet', 'presentation', 'archive', 'text', 'other', 'folder']) {
    assert.ok(CATEGORY_LABELS[c], c);
    assert.ok(categoryIcon(c), c);
  }
});

test('formatBytes is unchanged for Phase 2 callers', () => {
  assert.equal(formatBytes(1536), '1.50 KiB');
  assert.equal(formatBytes(0), '0 B');
});

test('describeActor names who acted, and says so when it was an administrator', () => {
  assert.equal(describeActor(entry('file.renamed', 'a.txt')), '', 'the owner\'s own actions carry no actor');
  const other = { ...entry('file.downloaded', 'a.txt'), actor_id: 'u2', actor_name: 'Bob', admin_action: false };
  assert.equal(describeActor(other), 'by Bob');
  const admin = { ...entry('file.trashed', 'a.txt'), actor_id: 'u3', actor_name: 'Root', admin_action: true };
  assert.equal(describeActor(admin), 'by Root (administrator)');
  assert.equal(describeActor({ ...other, actor_name: null }), 'by another user');
});

test('administrative events have wording and an icon', () => {
  assert.match(describeActivity(entry('admin.user_viewed', 'Alice')), /Viewed the account details of “Alice”/);
  assert.equal(activityIcon('admin.user_viewed'), 'shield');
});

const conn = (over = {}) => ({
  status: 'disconnected', last_seen_at: null, active_sessions: 0, open_sessions: 0, active_devices: 0, devices: 0, ...over,
});

test('connectionLabel reads naturally for connected, recently seen, and never seen users', () => {
  const now = new Date('2026-01-01T12:00:00Z');
  assert.equal(connectionLabel(conn({ status: 'connected' }), now), 'Connected');
  assert.equal(connectionLabel(conn(), now), 'Disconnected');
  assert.equal(connectionLabel(conn({ last_seen_at: '2026-01-01T11:59:40Z' }), now), 'Disconnected · last seen just now');
  assert.equal(connectionLabel(conn({ last_seen_at: '2026-01-01T11:30:00Z' }), now), 'Disconnected · last seen 30 min ago');
  assert.equal(connectionLabel(conn({ last_seen_at: '2026-01-01T07:00:00Z' }), now), 'Disconnected · last seen 5 h ago');
  assert.equal(connectionLabel(conn({ last_seen_at: '2025-12-25T12:00:00Z' }), now), 'Disconnected · last seen 7 days ago');
  // A clock a little ahead of the server must not print a negative age.
  assert.equal(connectionLabel(conn({ last_seen_at: '2026-01-01T12:00:30Z' }), now), 'Disconnected · last seen just now');
});

test('connectionDetail says what is keeping a user connected', () => {
  assert.equal(connectionDetail(conn()), '');
  assert.equal(connectionDetail(conn({ status: 'connected', active_sessions: 1 })), 'web');
  assert.equal(connectionDetail(conn({ status: 'connected', active_sessions: 2, active_devices: 1 })), '2 browsers + desktop device');
  assert.equal(connectionDetail(conn({ status: 'connected', active_devices: 3 })), '3 desktop devices');
});

test('usagePercent is bounded and tolerates empty or missing limits', () => {
  assert.equal(usagePercent(0, 100), 0);
  assert.equal(usagePercent(50, 100), 50);
  assert.equal(usagePercent(100, 100), 100);
  assert.equal(usagePercent(500, 100), 100, 'over quota still reads as full');
  assert.equal(usagePercent(10, 0), 0, 'no limit must not divide by zero');
  assert.equal(usagePercent(-5, 100), 0);
});

import { CHUNKED_THRESHOLD, DEFAULT_CHUNK, MAX_ATTEMPTS, backoffMs, chunkSizeFor, nextRange, offsetFromDetails, shouldRetry, shouldChunk } from './chunking.ts';
import { describeAudit, AUDIT_FILTERS } from './audit.ts';

test('nextRange walks a file in chunks and ends exactly at the size', () => {
  const size = 10_000_000, chunk = 4_000_000;
  const ranges = [];
  for (let r = nextRange(0, size, chunk); r; r = nextRange(r.end, size, chunk)) ranges.push([r.start, r.end]);
  assert.deepEqual(ranges, [[0, 4_000_000], [4_000_000, 8_000_000], [8_000_000, 10_000_000]]);
  assert.equal(nextRange(size, size, chunk), null);
  assert.equal(nextRange(0, 0, chunk), null, 'an empty file has nothing to send in chunks');
  assert.equal(nextRange(-1, size, chunk), null);
  assert.equal(nextRange(1.5, size, chunk), null);
  assert.equal(nextRange(0, size, 0), null);
});

test('resuming from a server-reported offset continues without gaps or overlap', () => {
  const size = 9_000_000, chunk = 4_000_000;
  const first = nextRange(0, size, chunk);
  const resumed = nextRange(offsetFromDetails({ offset: String(first.end) }), size, chunk);
  assert.deepEqual(resumed, { start: 4_000_000, end: 8_000_000 });
});

test('chunk size never exceeds what the proxy or the server allows', () => {
  assert.equal(chunkSizeFor(undefined), DEFAULT_CHUNK);
  assert.equal(chunkSizeFor(8 * 1024 * 1024), DEFAULT_CHUNK);
  assert.equal(chunkSizeFor(1024 * 1024), 1024 * 1024);
  assert.equal(chunkSizeFor(10), DEFAULT_CHUNK, 'an absurd server value falls back to the default');
  assert.ok(DEFAULT_CHUNK < 10 * 1000 * 1000, 'must stay below the 10 MB proxy cut-off');
});

test('only large files use the chunked path', () => {
  assert.equal(shouldChunk(CHUNKED_THRESHOLD - 1), false);
  assert.equal(shouldChunk(CHUNKED_THRESHOLD), true);
});

test('retry policy: network and server failures retry, client mistakes do not', () => {
  for (const s of [0, 408, 429, 500, 502, 503]) assert.equal(shouldRetry(s), true, String(s));
  for (const s of [400, 401, 403, 404, 409, 413, 415, 422]) assert.equal(shouldRetry(s), false, String(s));
  assert.ok(MAX_ATTEMPTS >= 3);
});

test('backoff grows and is capped', () => {
  assert.equal(backoffMs(1), 500);
  assert.equal(backoffMs(2), 1000);
  assert.equal(backoffMs(3), 2000);
  assert.equal(backoffMs(20), 15_000);
  assert.equal(backoffMs(0), 500);
});

test('offsetFromDetails rejects garbage', () => {
  assert.equal(offsetFromDetails({ offset: '123' }), 123);
  for (const d of [undefined, {}, { offset: 'x' }, { offset: '-1' }, { offset: '1.5' }]) assert.equal(offsetFromDetails(d), null);
});

const aud = (event, extra = {}) => ({ id: 1, at: '2026-01-01T00:00:00Z', event, success: true, actor_id: null, actor_label: 'a@example.com', target_user_id: null, ip: '1.2.3.4', detail: {}, ...extra });

test('describeAudit covers every event the server records', () => {
  // Kept in step with backend/internal/audit: an unknown event would show as raw text.
  const events = ['auth.login', 'auth.logout', 'auth.register', 'security.rate_limited', 'security.origin_blocked',
    'admin.user_disabled', 'admin.user_enabled', 'admin.sessions_revoked', 'admin.device_revoked', 'admin.quota_changed',
    'admin.share_granted', 'admin.share_revoked', 'admin.key_regenerated', 'share.key_generated',
    'system.backup', 'system.restore'];
  for (const ev of events) assert.notEqual(describeAudit(aud(ev)), ev, `${ev} has no description`);
  assert.equal(describeAudit(aud('something.new')), 'something.new');
});

test('describeAudit says why a sign-in failed and never invents success', () => {
  const t = describeAudit(aud('auth.login', { success: false, actor_label: 'bob@example.com', detail: { reason: 'invalid_credentials' } }));
  assert.match(t, /Failed sign-in for bob@example.com/);
  assert.match(t, /invalid credentials/);
  assert.doesNotMatch(describeAudit(aud('auth.login', { success: true })), /Failed/);
});

test('audit filters line up with the server prefixes', () => {
  assert.deepEqual(AUDIT_FILTERS.map((f) => f.value), ['', 'auth.', 'security.', 'admin.']);
});

test('describeAccess says how somebody\'s files were opened to me', () => {
  const w = (over) => ({ owner: { id: 'o', display_name: 'Ola' }, all: false, via: [], folders: [], ...over });
  assert.equal(describeAccess(w({ folders: [{ id: 'f', name: 'A' }] })), '1 folder');
  assert.equal(describeAccess(w({ folders: [{ id: 'f', name: 'A' }, { id: 'g', name: 'B' }] })), '2 folders');
  assert.equal(describeAccess(w({ all: true, via: ['share'] })), 'All folders');
  assert.match(describeAccess(w({ all: true, via: ['key'] })), /sharing key/);
  assert.match(describeAccess(w({ all: true, via: ['key', 'share'] })), /shared with you, and via/);
});

test('candidates leaves out people who already have access', () => {
  const dir = [{ id: 'a' }, { id: 'b' }, { id: 'c' }];
  assert.deepEqual(candidates(dir, [{ id: 'b' }]), [{ id: 'a' }, { id: 'c' }]);
  assert.deepEqual(candidates(dir, []), dir);
});

test('maskKey never shows more than the prefix', () => {
  const key = 'pck_' + 'A'.repeat(43);
  const m = maskKey(key);
  assert.ok(m.startsWith('pck_'));
  assert.ok(!m.includes('AAAA'));
  assert.equal(maskKey('abc'), '•••');
});
