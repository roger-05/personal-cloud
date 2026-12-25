'use client';

import { useCallback, useEffect, useState } from 'react';
import { Icon } from '@/components/Icon';
import { ConfirmDialog, FolderPicker, errorText } from '@/components/files/Dialogs';
import { api, type MyShares, type Sharee } from '@/lib/api';
import { formatRelative } from '@/lib/format';
import { PeopleDialog } from './PeopleDialog';

type Dlg =
  | { kind: 'pick' }
  | { kind: 'people'; folderId: string; name: string; already: Sharee[] }
  | { kind: 'all'; already: Sharee[] }
  | { kind: 'revoke'; label: string; message: string; run: () => Promise<void> };

export function PersonRow({ p, onRemove, what }: { p: Pick<Sharee, 'id' | 'display_name' | 'created_at'>; onRemove: () => void; what: string }) {
  return (
    <li className="share-row">
      <span>
        <strong>{p.display_name}</strong> <span className="muted">· since {formatRelative(p.created_at)}</span>
      </span>
      <button type="button" className="btn btn-quiet danger-text" onClick={onRemove} aria-label={`Remove ${p.display_name} from ${what}`}>
        Remove
      </button>
    </li>
  );
}

export function MySharedTab() {
  const [data, setData] = useState<MyShares | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [dlg, setDlg] = useState<Dlg | null>(null);

  const load = useCallback(async () => {
    try {
      setData(await api.myShares());
      setError(null);
    } catch (e) {
      setError(errorText(e));
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);

  const revoke = (label: string, message: string, run: () => Promise<void>) => setDlg({ kind: 'revoke', label, message, run });

  return (
    <>
      <section className="panel" aria-label="Folders I share">
        <div className="page-head-row">
          <div>
            <h2>Folders I share</h2>
            <p className="muted">Each person you add can open the folder and everything inside it, read-only. Nobody else can see it.</p>
          </div>
          <button type="button" className="btn btn-primary btn-with-icon" onClick={() => setDlg({ kind: 'pick' })}>
            <Icon name="folder-plus" size={16} /> Share a folder
          </button>
        </div>
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}
        {!data && !error && <p className="muted">Loading…</p>}
        {data && data.folders.length === 0 && <p className="empty">You are not sharing any folder.</p>}
        <ul className="share-list">
          {data?.folders.map((f) => (
            <li key={f.folder_id} className="share-card">
              <div className="share-top">
                <span className="result-name">
                  <Icon name="folder" size={18} className="icon-folder" /> {f.name}
                </span>
                <button
                  type="button"
                  className="btn btn-quiet"
                  onClick={() => setDlg({ kind: 'people', folderId: f.folder_id, name: f.name, already: f.users })}
                >
                  Add people
                </button>
              </div>
              <ul className="share-list">
                {f.users.map((u) => (
                  <PersonRow
                    key={u.id}
                    p={u}
                    what={f.name}
                    onRemove={() =>
                      revoke('Remove access', `${u.display_name} will no longer be able to open “${f.name}”. Their other access is not affected.`, async () => {
                        await api.revokeFolderShare(f.folder_id, u.id);
                        await load();
                      })
                    }
                  />
                ))}
              </ul>
            </li>
          ))}
        </ul>
      </section>

      <section className="panel" aria-label="All my folders">
        <div className="page-head-row">
          <div>
            <h2>All my folders</h2>
            <p className="muted">People who can open every folder you have, including ones you create later.</p>
          </div>
          <button type="button" className="btn btn-quiet" onClick={() => data && setDlg({ kind: 'all', already: [...data.all_folders, ...data.key_holders] })}>
            Add people
          </button>
        </div>
        {data && data.all_folders.length === 0 && <p className="empty">Nobody.</p>}
        <ul className="share-list">
          {data?.all_folders.map((u) => (
            <PersonRow
              key={u.id}
              p={u}
              what="all folders"
              onRemove={() =>
                revoke('Remove access', `${u.display_name} will no longer be able to open your folders through this access.`, async () => {
                  await api.revokeAllShare(u.id);
                  await load();
                })
              }
            />
          ))}
        </ul>
      </section>

      <section className="panel" aria-label="People using my key">
        <h2>People using my key</h2>
        <p className="muted">They entered your sharing key, which opens every folder you have. Generating a new key removes all of them at once.</p>
        {data && data.key_holders.length === 0 && <p className="empty">Nobody.</p>}
        <ul className="share-list">
          {data?.key_holders.map((u) => (
            <PersonRow
              key={u.id}
              p={u}
              what="my key"
              onRemove={() =>
                revoke('Remove access', `${u.display_name} will lose the access they got from your key. Your key itself stays the same.`, async () => {
                  await api.revokeKeyHolder(u.id);
                  await load();
                })
              }
            />
          ))}
        </ul>
      </section>

      {dlg?.kind === 'pick' && (
        <FolderPicker
          title="Choose a folder to share"
          confirmLabel="Choose this folder"
          currentParentId={null}
          disallowSameParent={false}
          requireFolder
          onPick={async (id) => {
            if (!id) return;
            const all = await api.listFolder(id);
            setDlg({ kind: 'people', folderId: id, name: all.folder?.name ?? 'this folder', already: data?.folders.find((f) => f.folder_id === id)?.users ?? [] });
          }}
          onClose={() => setDlg((d) => (d?.kind === 'pick' ? null : d))}
        />
      )}
      {dlg?.kind === 'people' && (
        <PeopleDialog
          title={`Share “${dlg.name}”`}
          confirmLabel="Share"
          already={dlg.already}
          onConfirm={async (ids) => {
            await api.shareFolder(dlg.folderId, ids);
            await load();
          }}
          onClose={() => setDlg(null)}
        />
      )}
      {dlg?.kind === 'all' && (
        <PeopleDialog
          title="Open all my folders to…"
          confirmLabel="Share everything"
          already={dlg.already}
          onConfirm={async (ids) => {
            await api.shareAll(ids);
            await load();
          }}
          onClose={() => setDlg(null)}
        />
      )}
      {dlg?.kind === 'revoke' && (
        <ConfirmDialog title="Remove access?" message={dlg.message} confirmLabel={dlg.label} busyLabel="Removing…" onConfirm={dlg.run} onClose={() => setDlg(null)} />
      )}
    </>
  );
}
