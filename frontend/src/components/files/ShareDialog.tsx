'use client';

import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { CopyButton } from '@/components/CopyButton';
import { Icon } from '@/components/Icon';
import { api, type Share } from '@/lib/api';
import { formatDateTime, formatRelative } from '@/lib/format';
import { Modal, errorText } from './Dialogs';

const PRESETS: { value: string; label: string; hours: number | null }[] = [
  { value: '1h', label: '1 hour', hours: 1 },
  { value: '1d', label: '1 day', hours: 24 },
  { value: '7d', label: '7 days', hours: 24 * 7 },
  { value: '30d', label: '30 days', hours: 24 * 30 },
  { value: 'never', label: 'Never', hours: null },
];

const iso = (hours: number) => new Date(Date.now() + hours * 3_600_000).toISOString();

export function statusLabel(s: Share): string {
  switch (s.status) {
    case 'active': return 'Active';
    case 'expired': return 'Expired';
    case 'revoked': return 'Revoked';
    default: return 'File in trash';
  }
}

export function ShareStatusBadge({ share }: { share: Share }) {
  return <span className={`badge${share.status === 'active' ? ' badge-ok' : ' badge-off'}`}>{statusLabel(share)}</span>;
}

export function ShareDialog({ fileId, fileName, onClose }: { fileId: string; fileName: string; onClose: () => void }) {
  const [shares, setShares] = useState<Share[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [fresh, setFresh] = useState<string | null>(null);
  const [editing, setEditing] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setShares((await api.sharesForFile(fileId)).shares);
    } catch (e) {
      setError(errorText(e));
    }
  }, [fileId]);
  useEffect(() => {
    void load();
  }, [load]);

  return (
    <Modal title={`Share “${fileName}”`} onClose={onClose} wide>
      <div className="modal-body">
        <NewShareForm
          onCreate={async (input) => {
            const { share } = await api.createShare(fileId, input);
            setFresh(share.id);
            await load();
          }}
        />
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}
        <h3 className="share-heading">Links for this file</h3>
        {shares === null ? (
          <p className="muted" role="status">Loading…</p>
        ) : shares.length === 0 ? (
          <p className="muted">No links yet. Anyone with a link can open this file, so share it only with people you trust.</p>
        ) : (
          <ul className="share-list" aria-label="Links for this file">
            {shares.map((s) => (
              <li key={s.id} className={`share-row${s.id === fresh ? ' fresh' : ''}`}>
                <ShareRow
                  share={s}
                  editing={editing === s.id}
                  onEdit={() => setEditing(editing === s.id ? null : s.id)}
                  onChanged={async () => {
                    setEditing(null);
                    await load();
                  }}
                />
              </li>
            ))}
          </ul>
        )}
        <div className="modal-actions">
          <button type="button" className="btn btn-quiet" onClick={onClose} data-autofocus>
            Done
          </button>
        </div>
      </div>
    </Modal>
  );
}

function ShareOptions({
  expiry,
  setExpiry,
  allowDownload,
  setAllowDownload,
  keepOption,
  children,
}: {
  expiry: string;
  setExpiry: (v: string) => void;
  allowDownload: boolean;
  setAllowDownload: (v: boolean) => void;
  keepOption?: boolean;
  children?: React.ReactNode;
}) {
  return (
    <div className="share-options">
      <label className="field-inline">
        <span>Expires after</span>
        <select value={expiry} onChange={(e) => setExpiry(e.target.value)}>
          {keepOption && <option value="keep">Keep current</option>}
          {PRESETS.map((p) => (
            <option key={p.value} value={p.value}>
              {p.label}
            </option>
          ))}
        </select>
      </label>
      {children}
      <label className="check">
        <input type="checkbox" checked={allowDownload} onChange={(e) => setAllowDownload(e.target.checked)} />
        <span>Allow downloading (otherwise view only)</span>
      </label>
    </div>
  );
}

function NewShareForm({ onCreate }: { onCreate: (i: { password?: string; allow_download: boolean; expires_at: string | null }) => Promise<void> }) {
  const [expiry, setExpiry] = useState('7d');
  const [password, setPassword] = useState('');
  const [allowDownload, setAllowDownload] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const hours = PRESETS.find((p) => p.value === expiry)?.hours ?? null;
      await onCreate({
        allow_download: allowDownload,
        expires_at: hours === null ? null : iso(hours),
        ...(password ? { password } : {}),
      });
      setPassword('');
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="share-new" onSubmit={(e) => void submit(e)}>
      <h3 className="share-heading">Create a link</h3>
      <ShareOptions expiry={expiry} setExpiry={setExpiry} allowDownload={allowDownload} setAllowDownload={setAllowDownload}>
        <label className="field-inline">
          <span>Password (optional)</span>
          <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" minLength={6} maxLength={128} placeholder="At least 6 characters" />
        </label>
      </ShareOptions>
      {error && (
        <p className="field-error" role="alert">
          {error}
        </p>
      )}
      <button type="submit" className="btn btn-primary btn-with-icon" disabled={busy}>
        <Icon name="link" size={16} />
        <span>{busy ? 'Creating…' : 'Create link'}</span>
      </button>
    </form>
  );
}

function ShareRow({ share, editing, onEdit, onChanged }: { share: Share; editing: boolean; onEdit: () => void; onChanged: () => Promise<void> }) {
  const [confirmRevoke, setConfirmRevoke] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const live = share.status !== 'revoked';

  async function revoke() {
    setBusy(true);
    setError(null);
    try {
      await api.revokeShare(share.id);
      await onChanged();
    } catch (e) {
      setError(errorText(e));
      setBusy(false);
    }
  }

  return (
    <>
      <div className="share-top">
        <ShareStatusBadge share={share} />
        {share.has_password && (
          <span className="badge" title="Protected by a password">
            <Icon name="lock" size={12} /> Password
          </span>
        )}
        {!share.allow_download && <span className="badge">View only</span>}
        <span className="muted">
          {share.expires_at
            ? share.status === 'expired'
              ? `Expired ${formatRelative(share.expires_at)}`
              : `Expires ${formatRelative(share.expires_at)} (${formatDateTime(share.expires_at)})`
            : 'Never expires'}
        </span>
      </div>
      {live && (
        <div className="share-url">
          <input readOnly value={share.url} aria-label="Share link" onFocus={(e) => e.currentTarget.select()} />
          <CopyButton text={share.url} />
        </div>
      )}
      <div className="share-bottom">
        <span className="muted">
          Opened {share.access_count} × · downloaded {share.download_count} ×
          {share.last_accessed_at ? ` · last ${formatRelative(share.last_accessed_at)}` : ''}
        </span>
        {live && (
          <span className="share-actions">
            <button type="button" className="btn btn-quiet" onClick={onEdit} aria-expanded={editing}>
              {editing ? 'Close editor' : 'Edit'}
            </button>
            {confirmRevoke ? (
              <>
                <button type="button" className="btn btn-quiet" onClick={() => setConfirmRevoke(false)} disabled={busy}>
                  Keep
                </button>
                <button type="button" className="btn btn-danger" onClick={() => void revoke()} disabled={busy}>
                  {busy ? 'Revoking…' : 'Revoke for everyone'}
                </button>
              </>
            ) : (
              <button type="button" className="btn btn-quiet danger-text" onClick={() => setConfirmRevoke(true)}>
                Revoke
              </button>
            )}
          </span>
        )}
      </div>
      {error && (
        <p className="field-error" role="alert">
          {error}
        </p>
      )}
      {editing && <ShareEditor share={share} onSaved={onChanged} />}
    </>
  );
}

function ShareEditor({ share, onSaved }: { share: Share; onSaved: () => Promise<void> }) {
  const [expiry, setExpiry] = useState('keep');
  const [allowDownload, setAllowDownload] = useState(share.allow_download);
  const [password, setPassword] = useState('');
  const [removePassword, setRemovePassword] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function save(e: FormEvent) {
    e.preventDefault();
    const body: { password?: string | null; allow_download?: boolean; expires_at?: string | null } = {};
    if (allowDownload !== share.allow_download) body.allow_download = allowDownload;
    if (expiry !== 'keep') {
      const hours = PRESETS.find((p) => p.value === expiry)?.hours ?? null;
      body.expires_at = hours === null ? null : iso(hours);
    }
    if (removePassword) body.password = null;
    else if (password) body.password = password;
    if (Object.keys(body).length === 0) {
      setError('Nothing has changed.');
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await api.updateShare(share.id, body);
      await onSaved();
    } catch (err) {
      setError(errorText(err));
      setBusy(false);
    }
  }

  return (
    <form className="share-editor" onSubmit={(e) => void save(e)}>
      <ShareOptions expiry={expiry} setExpiry={setExpiry} allowDownload={allowDownload} setAllowDownload={setAllowDownload} keepOption>
        <label className="field-inline">
          <span>{share.has_password ? 'New password' : 'Add a password'}</span>
          <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} disabled={removePassword} autoComplete="new-password" minLength={6} maxLength={128} placeholder={share.has_password ? 'Leave blank to keep the current one' : 'At least 6 characters'} />
        </label>
        {share.has_password && (
          <label className="check">
            <input type="checkbox" checked={removePassword} onChange={(e) => setRemovePassword(e.target.checked)} />
            <span>Remove the password</span>
          </label>
        )}
      </ShareOptions>
      {error && (
        <p className="field-error" role="alert">
          {error}
        </p>
      )}
      <button type="submit" className="btn btn-primary" disabled={busy}>
        {busy ? 'Saving…' : 'Save changes'}
      </button>
    </form>
  );
}
