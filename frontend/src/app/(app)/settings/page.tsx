'use client';

import Link from 'next/link';
import { useEffect, useState, type FormEvent } from 'react';
import { Field } from '@/components/Field';
import { StorageMeter } from '@/components/StorageMeter';
import { ThemeToggle } from '@/components/ThemeToggle';
import { api, ApiError, type AdminHealth, type MyDevice, type User } from '@/lib/api';
import { useAuth } from '@/lib/auth';
import { formatDateTime, formatRelative } from '@/lib/format';

const errorText = (e: unknown, fallback: string) => (e instanceof ApiError ? e.message : fallback);

function Account({ user }: { user: User }) {
  const { setUser } = useAuth();
  const [name, setName] = useState(user.display_name);
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);

  async function save(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    try {
      const r = await api.updateMe(name);
      setUser(r.user);
      setName(r.user.display_name);
      setMsg({ ok: true, text: 'Name saved.' });
    } catch (err) {
      setMsg({ ok: false, text: err instanceof ApiError ? err.details.display_name ?? err.message : 'Could not save.' });
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="panel" onSubmit={save} aria-label="Account">
      <h2>Account</h2>
      <Field label="Name" value={name} maxLength={100} required onChange={(e) => setName(e.target.value)} />
      <Field label="Email" value={user.email} readOnly hint="Your email is your sign-in and cannot be changed here." />
      <p className="muted">{user.role === 'admin' ? 'Administrator' : 'User'} · joined {formatDateTime(user.created_at)}</p>
      <div>
        <button className="btn btn-primary" disabled={busy || name.trim() === user.display_name}>
          Save name
        </button>
      </div>
      {msg && (
        <p role="status" className={msg.ok ? 'muted' : 'field-error'}>
          {msg.text}
        </p>
      )}
    </form>
  );
}

function Password() {
  const { setUser } = useAuth();
  const [f, setF] = useState({ current: '', next: '', again: '' });
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [msg, setMsg] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setMsg(null);
    if (f.next !== f.again) {
      setErrors({ again: 'The two new passwords do not match.' });
      return;
    }
    setBusy(true);
    setErrors({});
    try {
      const r = await api.changePassword({ current_password: f.current, new_password: f.next });
      setUser(r.user);
      setF({ current: '', next: '', again: '' });
      const n = r.other_sessions_ended;
      setMsg(n > 0 ? `Password changed. ${n} other browser${n === 1 ? ' was' : 's were'} signed out.` : 'Password changed.');
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) setErrors({ current: err.details.current_password ?? '', next: err.details.new_password ?? '' });
      else setErrors({ current: errorText(err, 'Could not change the password.') });
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="panel" onSubmit={submit} aria-label="Change password">
      <h2>Password</h2>
      <Field label="Current password" type="password" autoComplete="current-password" required value={f.current} error={errors.current} onChange={(e) => setF({ ...f, current: e.target.value })} />
      <Field label="New password" type="password" autoComplete="new-password" minLength={10} required value={f.next} error={errors.next} hint="At least 10 characters." onChange={(e) => setF({ ...f, next: e.target.value })} />
      <Field label="New password again" type="password" autoComplete="new-password" required value={f.again} error={errors.again} onChange={(e) => setF({ ...f, again: e.target.value })} />
      <p className="muted">Changing it signs you out of your other browsers. Desktop devices stay connected; sign them out below if needed.</p>
      <div>
        <button className="btn btn-primary" disabled={busy}>
          Change password
        </button>
      </div>
      {msg && <p role="status" className="muted">{msg}</p>}
    </form>
  );
}

function Devices() {
  const [devices, setDevices] = useState<MyDevice[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [confirm, setConfirm] = useState<string | null>(null);

  const load = () =>
    api
      .myDevices()
      .then((r) => setDevices(r.devices.filter((d) => !d.revoked_at)))
      .catch((e) => setError(errorText(e, 'Could not load your devices.')));
  useEffect(() => {
    void load();
  }, []);

  async function revoke(id: string) {
    try {
      await api.revokeMyDevice(id);
      setConfirm(null);
      await load();
    } catch (e) {
      setError(errorText(e, 'Could not sign the device out.'));
    }
  }

  return (
    <section className="panel panel-wide" aria-label="Your devices">
      <h2>Your desktop devices</h2>
      {error && <p className="field-error" role="alert">{error}</p>}
      {devices === null && !error && <p className="muted">Loading…</p>}
      {devices?.length === 0 && <p className="muted">No desktop devices are connected to your account.</p>}
      {!!devices?.length && (
        <div className="table-wrap">
          <table className="data-table">
            <thead>
              <tr><th>Device</th><th>Last seen</th><th /></tr>
            </thead>
            <tbody>
              {devices.map((d) => (
                <tr key={d.id}>
                  <td>
                    <strong>{d.name}</strong>
                    <div className="muted">{d.platform}{d.client_version ? ` · ${d.client_version}` : ''}</div>
                  </td>
                  <td>{d.last_seen_at ? formatRelative(d.last_seen_at) : 'never'}</td>
                  <td>
                    {confirm === d.id ? (
                      <>
                        <button className="btn btn-danger" onClick={() => void revoke(d.id)}>Sign out device</button>{' '}
                        <button className="btn btn-quiet" onClick={() => setConfirm(null)}>Cancel</button>
                      </>
                    ) : (
                      <button className="btn btn-quiet" onClick={() => setConfirm(d.id)}>Sign out</button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

function Server() {
  const [h, setH] = useState<AdminHealth | null>(null);
  const [origin, setOrigin] = useState('');
  useEffect(() => {
    setOrigin(window.location.origin);
    api.adminHealth().then(setH).catch(() => setH(null));
  }, []);
  const yes = (v?: boolean) => (v ? 'On' : 'Off');
  return (
    <section className="panel" aria-label="Server">
      <h2>Server</h2>
      <dl className="kv">
        <dt>Version</dt><dd>{h?.server.version ?? '…'}</dd>
        <dt>Address in use</dt><dd>{origin || '…'}</dd>
        <dt>HTTPS</dt><dd>{h ? yes(h.security.features.https_origin) : '…'}</dd>
        <dt>Encryption of files</dt><dd>{h ? yes(h.security.features.encryption_at_rest) : '…'}</dd>
      </dl>
      <p className="muted">
        Server options live in the <code>.env</code> file. Users, security log and health are on the <Link href="/admin">Admin page</Link>.
      </p>
    </section>
  );
}

export default function SettingsPage() {
  const { state } = useAuth();
  if (state.status !== 'authenticated') return null;
  const { user } = state;
  return (
    <>
      <header className="page-head">
        <h1>Settings</h1>
      </header>
      <div className="grid">
        <Account user={user} />
        <Password />
        <section className="panel" aria-label="Storage">
          <h2>Storage</h2>
          <StorageMeter />
        </section>
        <section className="panel" aria-label="Appearance">
          <h2>Appearance</h2>
          <p className="muted">Switch between the light and dark theme.</p>
          <div><ThemeToggle /></div>
        </section>
        <Devices />
        {user.role === 'admin' && <Server />}
      </div>
    </>
  );
}
