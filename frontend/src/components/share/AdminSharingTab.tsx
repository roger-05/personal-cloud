'use client';

import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { ConfirmDialog, errorText } from '@/components/files/Dialogs';
import { api, type Person, type SharingRelation } from '@/lib/api';
import { formatRelative } from '@/lib/format';

// Who has opened what to whom. Administrators see relationships only: never a sharing key, and never anybody's files.
export function AdminSharingTab({ selfId }: { selfId: string }) {
  const [rels, setRels] = useState<SharingRelation[] | null>(null);
  const [users, setUsers] = useState<Person[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [revoke, setRevoke] = useState<SharingRelation | null>(null);
  const [owner, setOwner] = useState('');
  const [grantee, setGrantee] = useState('');
  const [keyUser, setKeyUser] = useState('');
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [regen, setRegen] = useState<Person | null>(null);

  const load = useCallback(async () => {
    try {
      const [r, u] = await Promise.all([api.adminSharing(), api.shareUsers()]);
      setRels(r.relations);
      setUsers(u.users);
      setError(null);
    } catch (e) {
      setError(errorText(e));
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);

  // The directory leaves out the person asking; an administrator can still be an owner or a grantee of their own folders.
  const everyone = users;

  async function grant(e: FormEvent) {
    e.preventDefault();
    setMsg(null);
    try {
      await api.adminGrantShare({ owner_id: owner, grantee_id: grantee });
      setMsg({ ok: true, text: 'Access granted.' });
      await load();
    } catch (err) {
      setMsg({ ok: false, text: errorText(err) });
    }
  }

  return (
    <>
      <section className="panel panel-wide" aria-label="Sharing relationships">
        <h2>Sharing relationships</h2>
        <p className="muted">Who has opened what to whom. You cannot see anyone’s files or sharing keys from here, and you cannot open anyone’s files for yourself.</p>
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}
        {!rels && !error && <p className="muted">Loading…</p>}
        {rels?.length === 0 && <p className="empty">Nothing is shared.</p>}
        {rels && rels.length > 0 && (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr>
                  <th>Owner</th>
                  <th>Shared</th>
                  <th>With</th>
                  <th>How</th>
                  <th>Since</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {rels.map((r) => (
                  <tr key={`${r.kind}-${r.id}`}>
                    <td>{r.owner.display_name}</td>
                    <td>{r.folder ? r.folder.name : 'All folders'}</td>
                    <td>{r.grantee.display_name}</td>
                    <td>{r.via === 'key' ? 'Sharing key' : 'Shared by owner'}</td>
                    <td>{formatRelative(r.created_at)}</td>
                    <td>
                      <button type="button" className="btn btn-quiet danger-text" onClick={() => setRevoke(r)}>
                        Revoke
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="panel" aria-label="Grant access on a user's behalf">
        <h2>Grant access for a user</h2>
        <p className="muted">Opens all of the owner’s folders to the other person. Recorded in the audit log. You cannot grant yourself access to another user’s files.</p>
        <form className="search-form" onSubmit={(e) => void grant(e)}>
          <select className="modal-input" value={owner} onChange={(e) => setOwner(e.target.value)} aria-label="Owner">
            <option value="">Owner…</option>
            {everyone.filter((u) => u.id !== selfId).map((u) => (
              <option key={u.id} value={u.id}>
                {u.display_name}
              </option>
            ))}
          </select>
          <select className="modal-input" value={grantee} onChange={(e) => setGrantee(e.target.value)} aria-label="Give access to">
            <option value="">Give access to…</option>
            {everyone.filter((u) => u.id !== owner && u.id !== selfId).map((u) => (
              <option key={u.id} value={u.id}>
                {u.display_name}
              </option>
            ))}
          </select>
          <button type="submit" className="btn btn-primary" disabled={!owner || !grantee}>
            Grant
          </button>
        </form>
        {msg && (
          <p className={msg.ok ? 'muted' : 'field-error'} role={msg.ok ? 'status' : 'alert'}>
            {msg.text}
          </p>
        )}
      </section>

      <section className="panel" aria-label="Regenerate a user's key">
        <h2>Regenerate a user’s sharing key</h2>
        <p className="muted">Ends the old key straight away and everything it unlocked. You will not be shown the new key; its owner finds it under Share key.</p>
        <div className="search-form">
          <select className="modal-input" value={keyUser} onChange={(e) => setKeyUser(e.target.value)} aria-label="User">
            <option value="">User…</option>
            {everyone.map((u) => (
              <option key={u.id} value={u.id}>
                {u.display_name}
              </option>
            ))}
          </select>
          <button type="button" className="btn btn-danger" disabled={!keyUser} onClick={() => setRegen(everyone.find((u) => u.id === keyUser) ?? null)}>
            Regenerate
          </button>
        </div>
      </section>

      {revoke && (
        <ConfirmDialog
          title="Revoke this access?"
          message={
            <>
              {revoke.grantee.display_name} will no longer be able to open {revoke.folder ? `“${revoke.folder.name}”` : 'all folders'} of {revoke.owner.display_name}. This is recorded in the audit log.
            </>
          }
          confirmLabel="Revoke"
          busyLabel="Revoking…"
          onConfirm={async () => {
            await api.adminRevokeShare(revoke.kind, revoke.id);
            await load();
          }}
          onClose={() => setRevoke(null)}
        />
      )}
      {regen && (
        <ConfirmDialog
          title="Regenerate sharing key?"
          message={<>{regen.display_name}’s current key stops working now, and everyone who used it loses that access. Folders {regen.display_name} shared explicitly are not affected.</>}
          confirmLabel="Regenerate"
          busyLabel="Regenerating…"
          onConfirm={async () => {
            await api.adminRegenerateKey(regen.id);
            await load();
            setKeyUser('');
          }}
          onClose={() => setRegen(null)}
        />
      )}
    </>
  );
}
