'use client';

import { useCallback, useEffect, useState } from 'react';
import { api, ApiError, type AdminHealth } from '@/lib/api';
import { formatBytes, formatRelative } from '@/lib/format';

const REFRESH_MS = 20_000;

function duration(seconds: number): string {
  const d = Math.floor(seconds / 86400);
  const h = Math.floor((seconds % 86400) / 3600);
  const m = Math.floor((seconds % 3600) / 60);
  return d > 0 ? `${d}d ${h}h` : h > 0 ? `${h}h ${m}m` : `${m}m`;
}

function Meter({ label, used, total }: { label: string; used: number; total: number }) {
  const pct = total > 0 ? Math.min(100, (used / total) * 100) : 0;
  const level = pct >= 95 ? 'danger' : pct >= 85 ? 'warn' : 'ok';
  return (
    <div className={`meter meter-compact meter-${level}`}>
      <div className="meter-bar" role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(pct)}>
        <div className="meter-fill" style={{ width: `${pct}%` }} />
      </div>
      <span className="meter-text">
        {formatBytes(used)} of {formatBytes(total)}
      </span>
    </div>
  );
}

function Flag({ on, label, hint }: { on: boolean; label: string; hint?: string }) {
  return (
    <li title={hint}>
      <span className={`dot ${on ? 'dot-ok' : ''}`} aria-hidden="true" /> <span>{label}</span>
      <span className="muted"> · {on ? 'on' : 'off'}</span>
    </li>
  );
}

export function HealthTab() {
  const [h, setH] = useState<AdminHealth | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [verify, setVerify] = useState<string | null>(null);
  const [verifying, setVerifying] = useState(false);

  const load = useCallback(async () => {
    try {
      setH(await api.adminHealth());
      setError(null);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : 'Could not load server health.');
    }
  }, []);

  useEffect(() => {
    void load();
    const t = setInterval(() => void load(), REFRESH_MS);
    return () => clearInterval(t);
  }, [load]);

  async function runVerify() {
    setVerifying(true);
    setVerify(null);
    try {
      const r = await api.adminVerifyStorage();
      setVerify(
        r.ok
          ? `Checked ${r.checked} stored objects: all present with the expected size.`
          : `Checked ${r.checked} stored objects: ${r.problems.length} problem(s) — ${r.problems
              .slice(0, 5)
              .map((p) => p.kind)
              .join(', ')}. Restore from a backup and run “pcctl fsck” for details.`,
      );
    } catch (e) {
      setVerify(e instanceof ApiError ? e.message : 'The check could not run.');
    } finally {
      setVerifying(false);
    }
  }

  if (error) {
    return (
      <section className="panel panel-wide">
        <p className="field-error" role="alert">
          {error}
        </p>
      </section>
    );
  }
  if (!h) {
    return (
      <section className="panel panel-wide">
        <p className="muted" role="status">
          Loading…
        </p>
      </section>
    );
  }
  const o = h.storage.objects;
  const f = h.security.features;
  return (
    <>
      {h.alerts.length > 0 && (
        <section className="panel panel-wide" aria-label="Alerts">
          <h2>Needs attention</h2>
          <ul className="activity-list">
            {h.alerts.map((a) => (
              <li key={a.code} role={a.level === 'critical' ? 'alert' : undefined}>
                <span className={`badge ${a.level === 'critical' ? 'badge-off' : 'badge-admin'}`}>{a.level}</span>
                <span>{a.message}</span>
              </li>
            ))}
          </ul>
        </section>
      )}

      <section className="panel panel-wide" aria-label="Server">
        <h2>Server</h2>
        <dl className="kv">
          <dt>Version</dt>
          <dd>{h.server.version}</dd>
          <dt>Running for</dt>
          <dd>{duration(h.server.uptime_seconds)}</dd>
          <dt>Database</dt>
          <dd>
            <span className={`dot ${h.database.ok ? 'dot-ok' : ''}`} aria-hidden="true" /> {h.database.ok ? 'reachable' : 'unreachable'} · {h.database.latency_ms.toFixed(1)} ms
            {h.database.size_bytes !== undefined && ` · ${formatBytes(h.database.size_bytes)}`} · schema {h.database.schema_version ?? '?'}
          </dd>
          <dt>Connections</dt>
          <dd>
            {h.database.connections.open} open ({h.database.connections.idle} idle, max {h.database.connections.max})
          </dd>
          <dt>Maintenance</dt>
          <dd>{h.maintenance.last_run_at ? `last ran ${formatRelative(h.maintenance.last_run_at)}` : 'has not run yet'}</dd>
          <dt>Users</dt>
          <dd>
            {h.users.total} ({h.users.active} active, {h.users.admins} admin) · {h.users.online} online
          </dd>
          <dt>Desktop devices</dt>
          <dd>
            {h.devices.registered} registered · {h.devices.connected} connected
          </dd>
          {h.uploads && (
            <>
              <dt>Uploads in progress</dt>
              <dd>
                {h.uploads.active + h.uploads.completing}
                {h.uploads.declared_bytes > 0 && ` · ${formatBytes(h.uploads.received_bytes)} of ${formatBytes(h.uploads.declared_bytes)} received`}
              </dd>
            </>
          )}
        </dl>
      </section>

      <section className="panel panel-wide" aria-label="Storage">
        <h2>Storage</h2>
        {h.storage.disk_total_bytes ? (
          <Meter label="Disk used" used={h.storage.disk_total_bytes - (h.storage.disk_free_bytes ?? 0)} total={h.storage.disk_total_bytes} />
        ) : null}
        <dl className="kv">
          <dt>Charged to users</dt>
          <dd>{formatBytes(h.storage.users_used_bytes)}</dd>
          {o && (
            <>
              <dt>Actually stored</dt>
              <dd>
                {formatBytes(o.physical_bytes)} in {o.objects} objects
                {o.saved_bytes > 0 && ` · deduplication saves ${formatBytes(o.saved_bytes)} (${o.shared_objects} shared)`}
              </dd>
              <dt>Encryption</dt>
              <dd>
                {o.encrypted_objects} encrypted · {o.plaintext_objects} not encrypted
                {f.encryption_at_rest && o.plaintext_objects > 0 && ' — run “pcctl encrypt-existing” to encrypt the rest'}
              </dd>
            </>
          )}
          <dt>Deletions waiting</dt>
          <dd>{h.storage.pending_deletions}</dd>
        </dl>
        {h.storage.top_users && h.storage.top_users.length > 0 && (
          <>
            <h3>Largest users</h3>
            <ul className="activity-list">
              {h.storage.top_users.map((u) => (
                <li key={u.id}>
                  <span>{u.display_name}</span>
                  <span className="muted">
                    {formatBytes(u.used_bytes)} of {formatBytes(u.limit_bytes)}
                  </span>
                </li>
              ))}
            </ul>
          </>
        )}
        {o && (
          <p>
            <button type="button" className="btn" onClick={() => void runVerify()} disabled={verifying}>
              {verifying ? 'Checking…' : 'Check stored files'}
            </button>{' '}
            {verify && (
              <span role="status" className="muted">
                {verify}
              </span>
            )}
          </p>
        )}
      </section>

      <section className="panel panel-wide" aria-label="Security">
        <h2>Security</h2>
        <ul className="activity-list">
          <Flag on={f.https_origin} label="HTTPS address" hint="APP_ORIGIN starts with https://" />
          <Flag on={f.secure_cookies} label="Secure cookies" />
          <Flag on={f.hsts} label="HSTS" />
          <Flag on={f.encryption_at_rest} label="Encryption at rest (server-side)" hint={f.encryption_key_id ? `key id ${f.encryption_key_id}` : undefined} />
          <Flag on={f.deduplication} label="Deduplication" />
          <Flag on={f.rate_limiting} label="Rate limiting" />
          <Flag on={f.session_idle_ttl_seconds > 0} label="Idle session expiry" />
        </ul>
        <p className="muted">Encryption at rest protects the stored files if the disk or a copy of the storage folder is stolen. It is not end-to-end encryption: this server can read your files.</p>
        {h.security.last_24h && (
          <p className="muted">
            Last 24 hours: {h.security.last_24h.logins_24h} sign-ins, {h.security.last_24h.failed_logins_24h} failed, {h.security.last_24h.rate_limited_24h} throttled, {h.security.last_24h.admin_actions_24h} administrative actions.
          </p>
        )}
      </section>
    </>
  );
}
