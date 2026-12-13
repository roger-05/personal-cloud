'use client';

import { useCallback, useEffect, useState } from 'react';
import { Icon } from '@/components/Icon';
import { useAuth } from '@/lib/auth';
import {
  api,
  ApiError,
  type AdminActivityEntry,
  type AdminDevice,
  type AdminSession,
  type AdminUser,
} from '@/lib/api';
import { activityIcon, describeActivity, describeActor } from '@/lib/activity';
import { formatBytes, formatDateTime, formatRelative } from '@/lib/format';
import { HealthTab } from '@/components/admin/HealthTab';
import { SecurityTab } from '@/components/admin/SecurityTab';
import { connectionDetail, connectionLabel, usagePercent } from '@/lib/presence';

const REFRESH_MS = 15_000;

type Tab = 'users' | 'health' | 'security' | 'audit';

// Administration: who the users are, whether they are connected, how much storage they use, and what they have been doing.
export default function AdminPage() {
  const { state } = useAuth();
  const [tab, setTab] = useState<Tab>('users');

  if (state.status !== 'authenticated') return null;
  if (state.user.role !== 'admin') {
    return (
      <>
        <header className="page-head">
          <h1>Administration</h1>
        </header>
        <section className="panel" role="alert">
          <p className="empty">This area is for administrators.</p>
        </section>
      </>
    );
  }

  return (
    <>
      <header className="page-head">
        <h1>Administration</h1>
        <p className="muted">Users, connection status, storage, server health, and a record of security events and administrative actions.</p>
      </header>
      <div className="tabs" role="tablist" aria-label="Administration">
        <button type="button" role="tab" aria-selected={tab === 'users'} className={`tab${tab === 'users' ? ' active' : ''}`} onClick={() => setTab('users')}>
          Users
        </button>
        <button type="button" role="tab" aria-selected={tab === 'health'} className={`tab${tab === 'health' ? ' active' : ''}`} onClick={() => setTab('health')}>
          Server health
        </button>
        <button type="button" role="tab" aria-selected={tab === 'security'} className={`tab${tab === 'security' ? ' active' : ''}`} onClick={() => setTab('security')}>
          Security log
        </button>
        <button type="button" role="tab" aria-selected={tab === 'audit'} className={`tab${tab === 'audit' ? ' active' : ''}`} onClick={() => setTab('audit')}>
          Audit log
        </button>
      </div>
      {tab === 'users' ? <UsersTab selfId={state.user.id} /> : tab === 'health' ? <HealthTab /> : tab === 'security' ? <SecurityTab /> : <AuditTab />}
    </>
  );
}

function errorText(e: unknown, fallback: string) {
  return e instanceof ApiError ? e.message : fallback;
}

function StatusCell({ user }: { user: AdminUser }) {
  const on = user.connection.status === 'connected';
  const detail = connectionDetail(user.connection);
  return (
    <span className="status" title={connectionLabel(user.connection)}>
      <span className={`dot ${on ? 'dot-ok' : ''}`} aria-hidden="true" />
      <span>
        {on ? 'Connected' : 'Disconnected'}
        <small className="muted">
          {on ? (detail ? ` · ${detail}` : '') : user.connection.last_seen_at ? ` · ${formatRelative(user.connection.last_seen_at)}` : ''}
        </small>
      </span>
    </span>
  );
}

function StorageCell({ user }: { user: AdminUser }) {
  const pct = usagePercent(user.storage.used_bytes, user.storage.limit_bytes);
  const level = pct >= 95 ? 'danger' : pct >= 85 ? 'warn' : 'ok';
  return (
    <div className={`meter meter-compact meter-${level}`}>
      <div
        className="meter-bar"
        role="progressbar"
        aria-label={`Storage used by ${user.display_name}`}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={pct}
        aria-valuetext={`${formatBytes(user.storage.used_bytes)} of ${formatBytes(user.storage.limit_bytes)} used`}
      >
        <div className="meter-fill" style={{ width: `${Math.max(pct, user.storage.used_bytes > 0 ? 1.5 : 0)}%` }} />
      </div>
      <span className="meter-text">
        {formatBytes(user.storage.used_bytes)} of {formatBytes(user.storage.limit_bytes)} · {user.storage.file_count} files
      </span>
    </div>
  );
}

function AddUser({ onAdded }: { onAdded: () => void }) {
  const [f, setF] = useState({ display_name: '', email: '', password: '' });
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    try {
      await api.adminCreateUser(f);
      setMsg({ ok: true, text: `Added ${f.email}. Share the password with them; they can change it after signing in.` });
      setF({ display_name: '', email: '', password: '' });
      onAdded();
    } catch (err) {
      setMsg({ ok: false, text: errorText(err, 'Could not add the user.') });
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="panel panel-wide" onSubmit={submit} aria-label="Add user">
      <h2>Add user</h2>
      <div className="row">
        <input aria-label="Name" placeholder="Name" required value={f.display_name} onChange={(e) => setF({ ...f, display_name: e.target.value })} />
        <input aria-label="Email" placeholder="Email" type="email" required value={f.email} onChange={(e) => setF({ ...f, email: e.target.value })} />
        <input aria-label="Password" placeholder="Password (10+ characters)" type="password" minLength={10} required value={f.password} onChange={(e) => setF({ ...f, password: e.target.value })} />
        <button className="btn btn-primary" disabled={busy}>Add</button>
      </div>
      {msg && <p role="status" className={msg.ok ? 'muted' : 'field-error'}>{msg.text}</p>}
    </form>
  );
}

function UsersTab({ selfId }: { selfId: string }) {
  const [users, setUsers] = useState<AdminUser[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [selected, setSelected] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const r = await api.adminUsers();
      setUsers(r.users);
      setError(null);
    } catch (e) {
      setError(errorText(e, 'Could not load users.'));
    }
  }, []);

  useEffect(() => {
    void load();
    const t = setInterval(() => void load(), REFRESH_MS);
    return () => clearInterval(t);
  }, [load]);

  const connected = users?.filter((u) => u.connection.status === 'connected').length ?? 0;

  return (
    <>
      <AddUser onAdded={() => void load()} />
      <section className="panel panel-wide" aria-label="Registered users">
        {error ? (
          <p className="field-error" role="alert">
            {error}
          </p>
        ) : users === null ? (
          <p className="muted" role="status">
            Loading…
          </p>
        ) : (
          <>
            <p className="muted" role="status">
              {users.length} {users.length === 1 ? 'user' : 'users'} · {connected} connected
            </p>
            <div className="table-wrap">
              <table className="data-table">
                <thead>
                  <tr>
                    <th scope="col">User</th>
                    <th scope="col">Status</th>
                    <th scope="col">Storage</th>
                    <th scope="col">Last activity</th>
                    <th scope="col">
                      <span className="sr-only">Details</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {users.map((u) => (
                    <tr key={u.id} className={selected === u.id ? 'selected' : undefined}>
                      <td>
                        <strong>{u.display_name}</strong>
                        {u.role === 'admin' && <span className="badge badge-admin"> Admin</span>}
                        {!u.is_active && <span className="badge badge-off"> Disabled</span>}
                        {u.id === selfId && <span className="muted"> (you)</span>}
                        <div className="muted">{u.email}</div>
                      </td>
                      <td>
                        <StatusCell user={u} />
                      </td>
                      <td>
                        <StorageCell user={u} />
                      </td>
                      <td className="muted">
                        {u.last_activity_at ? (
                          <time dateTime={u.last_activity_at} title={formatDateTime(u.last_activity_at)}>
                            {formatRelative(u.last_activity_at)}
                          </time>
                        ) : (
                          'None yet'
                        )}
                      </td>
                      <td>
                        <button
                          type="button"
                          className="btn btn-quiet"
                          aria-expanded={selected === u.id}
                          onClick={() => setSelected(selected === u.id ? null : u.id)}
                        >
                          {selected === u.id ? 'Hide' : 'Details'}
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </>
        )}
      </section>
      {selected && <UserDetail id={selected} selfId={selfId} onClose={() => setSelected(null)} onChanged={() => void load()} />}
    </>
  );
}

function UserDetail({ id, selfId, onClose, onChanged }: { id: string; selfId: string; onClose: () => void; onChanged: () => void }) {
  const [data, setData] = useState<{
    user: AdminUser;
    sessions: AdminSession[];
    devices: AdminDevice[];
    recent_activity: AdminActivityEntry[];
  } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [reload, setReload] = useState(0);

  useEffect(() => {
    let cancelled = false;
    setError(null);
    api
      .adminUser(id)
      .then((r) => !cancelled && setData(r))
      .catch((e) => !cancelled && setError(errorText(e, 'Could not load this user.')));
    return () => {
      cancelled = true;
    };
  }, [id, reload]);

  return (
    <section className="panel panel-wide" aria-label="User details">
      <div className="page-head-row">
        <h2>{data ? data.user.display_name : 'User details'}</h2>
        <button type="button" className="btn btn-quiet" onClick={onClose}>
          Close
        </button>
      </div>
      {error ? (
        <p className="field-error" role="alert">
          {error}
        </p>
      ) : !data ? (
        <p className="muted" role="status">
          Loading…
        </p>
      ) : (
        <>
          <p className="notice" role="note">
            Opening this page is recorded in the activity log.
          </p>
          <dl className="kv">
            <dt>Email</dt>
            <dd>{data.user.email}</dd>
            <dt>Status</dt>
            <dd>{connectionLabel(data.user.connection)}</dd>
            <dt>Joined</dt>
            <dd>{formatDateTime(data.user.created_at)}</dd>
            <dt>Storage</dt>
            <dd>
              {formatBytes(data.user.storage.used_bytes)} of {formatBytes(data.user.storage.limit_bytes)} · {data.user.storage.file_count} files ·{' '}
              {data.user.storage.folder_count} folders
            </dd>
          </dl>

          <AccountActions user={data.user} isSelf={data.user.id === selfId} onChanged={() => { onChanged(); setReload((n) => n + 1); }} />

          <h3>Web sessions</h3>
          {data.sessions.length === 0 ? (
            <p className="empty">No signed-in browsers.</p>
          ) : (
            <ul className="activity-list">
              {data.sessions.map((s) => (
                <li key={s.id}>
                  <span className={`dot ${s.active ? 'dot-ok' : ''}`} aria-hidden="true" />
                  <span>
                    {s.active ? 'Active' : 'Idle'} · {s.ip_address || 'unknown address'} · {shortAgent(s.user_agent)}
                  </span>
                  <time className="muted" dateTime={s.last_seen_at} title={formatDateTime(s.last_seen_at)}>
                    seen {formatRelative(s.last_seen_at)}
                  </time>
                </li>
              ))}
            </ul>
          )}

          <h3>Desktop devices</h3>
          {data.devices.length === 0 ? (
            <p className="empty">No desktop devices.</p>
          ) : (
            <ul className="activity-list">
              {data.devices.map((d) => (
                <li key={d.id}>
                  <span className={`dot ${d.active ? 'dot-ok' : ''}`} aria-hidden="true" />
                  <span>
                    {d.name} · {d.platform} {d.client_version} · {d.active ? 'connected' : 'not connected'}
                  </span>
                  <time className="muted" dateTime={d.last_seen_at ?? undefined}>
                    {d.last_seen_at ? `seen ${formatRelative(d.last_seen_at)}` : 'never seen'}
                  </time>
                </li>
              ))}
            </ul>
          )}

          <h3>Recent activity</h3>
          <AuditList entries={data.recent_activity} empty="No activity yet." />
        </>
      )}
    </section>
  );
}

function shortAgent(ua: string): string {
  if (!ua) return 'unknown browser';
  const browser = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : 'a browser';
  const os = /Windows/.test(ua) ? 'Windows' : /Android/.test(ua) ? 'Android' : /iPhone|iPad/.test(ua) ? 'iOS' : /Mac OS X/.test(ua) ? 'macOS' : /Linux/.test(ua) ? 'Linux' : '';
  return os ? `${browser} on ${os}` : browser;
}

function AuditList({ entries, empty }: { entries: AdminActivityEntry[]; empty: string }) {
  if (entries.length === 0) return <p className="empty">{empty}</p>;
  return (
    <ul className="activity-list">
      {entries.map((e) => {
        const actor = describeActor(e);
        return (
          <li key={e.id}>
            <Icon name={activityIcon(e.event)} size={18} />
            <span>
              {describeActivity(e)}
              <span className="muted">
                {' '}
                · {e.owner_name}’s files{actor ? ` · ${actor}` : ''}
              </span>
            </span>
            <time className="muted" dateTime={e.created_at} title={formatDateTime(e.created_at)}>
              {formatRelative(e.created_at)}
            </time>
          </li>
        );
      })}
    </ul>
  );
}

function AuditTab() {
  const [adminOnly, setAdminOnly] = useState(true);
  const [entries, setEntries] = useState<AdminActivityEntry[] | null>(null);
  const [next, setNext] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);

  const load = useCallback(async () => {
    setEntries(null);
    try {
      const r = await api.adminActivity({ admin_only: adminOnly, limit: 50 });
      setEntries(r.entries);
      setNext(r.next_before);
      setError(null);
    } catch (e) {
      setError(errorText(e, 'Could not load the audit log.'));
    }
  }, [adminOnly]);
  useEffect(() => {
    void load();
  }, [load]);

  async function more() {
    setLoadingMore(true);
    try {
      const r = await api.adminActivity({ admin_only: adminOnly, limit: 50, before: next });
      setEntries((cur) => [...(cur ?? []), ...r.entries]);
      setNext(r.next_before);
    } catch (e) {
      setError(errorText(e, 'Could not load more.'));
    } finally {
      setLoadingMore(false);
    }
  }

  return (
    <section className="panel panel-wide" aria-label="Audit log">
      <div className="segmented" role="group" aria-label="Which entries">
        <button type="button" aria-pressed={adminOnly} onClick={() => setAdminOnly(true)}>
          Administrative actions
        </button>
        <button type="button" aria-pressed={!adminOnly} onClick={() => setAdminOnly(false)}>
          All activity
        </button>
      </div>
      {error ? (
        <p className="field-error" role="alert">
          {error}
        </p>
      ) : entries === null ? (
        <p className="muted" role="status">
          Loading…
        </p>
      ) : (
        <>
          <AuditList entries={entries} empty={adminOnly ? 'No administrative actions have been recorded.' : 'No activity to show.'} />
          {next > 0 && (
            <button type="button" className="btn btn-quiet load-more" onClick={() => void more()} disabled={loadingMore}>
              {loadingMore ? 'Loading…' : 'Load more'}
            </button>
          )}
        </>
      )}
    </section>
  );
}

const GIB = 1024 ** 3;

function AccountActions({ user, isSelf, onChanged }: { user: AdminUser; isSelf: boolean; onChanged: () => void }) {
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState<string | null>(null);
  const [quota, setQuota] = useState('');

  async function run(fn: () => Promise<string>) {
    setBusy(true);
    setMessage(null);
    try {
      setMessage(await fn());
      onChanged();
    } catch (e) {
      setMessage(errorText(e, 'That did not work.'));
    } finally {
      setBusy(false);
    }
  }

  const gib = Number(quota);
  const quotaOk = quota.trim() !== '' && Number.isFinite(gib) && gib >= 0;

  return (
    <>
      <h3>Account</h3>
      <div className="actions">
        {user.is_active ? (
          <button
            type="button"
            className="btn btn-danger"
            disabled={busy || isSelf}
            title={isSelf ? 'You cannot disable your own account' : undefined}
            onClick={() => {
              if (!window.confirm(`Disable ${user.display_name}? They are signed out everywhere and their desktop devices are disconnected for good.`)) return;
              void run(async () => {
                await api.adminSetUserActive(user.id, false);
                return 'Account disabled.';
              });
            }}
          >
            Disable account
          </button>
        ) : (
          <button
            type="button"
            className="btn"
            disabled={busy}
            onClick={() =>
              void run(async () => {
                await api.adminSetUserActive(user.id, true);
                return 'Account enabled. Desktop devices must be set up again.';
              })
            }
          >
            Enable account
          </button>
        )}{' '}
        <button
          type="button"
          className="btn"
          disabled={busy}
          onClick={() =>
            void run(async () => {
              const r = await api.adminRevokeSessions(user.id);
              return `Signed out of ${r.revoked_sessions} browser${r.revoked_sessions === 1 ? '' : 's'}.`;
            })
          }
        >
          Sign out of all browsers
        </button>
      </div>
      <form
        className="actions"
        onSubmit={(e) => {
          e.preventDefault();
          if (!quotaOk) return;
          void run(async () => {
            await api.adminSetQuota(user.id, Math.round(gib * GIB));
            setQuota('');
            return `Storage limit set to ${gib} GiB.`;
          });
        }}
      >
        <label>
          Storage limit (GiB){' '}
          <input type="number" min={0} step="any" value={quota} onChange={(e) => setQuota(e.target.value)} placeholder="e.g. 50" />
        </label>{' '}
        <button type="submit" className="btn" disabled={busy || !quotaOk}>
          Set
        </button>{' '}
        <button type="button" className="btn btn-quiet" disabled={busy} onClick={() => void run(async () => { await api.adminSetQuota(user.id, null); return 'Storage limit reset to the server default.'; })}>
          Use default
        </button>
      </form>
      {message && (
        <p role="status" className="muted">
          {message}
        </p>
      )}
    </>
  );
}
