'use client';

import { useCallback, useEffect, useState } from 'react';
import { Icon } from '@/components/Icon';
import { ConfirmDialog, Modal, errorText } from '@/components/files/Dialogs';
import { api, type LocalLink, type LocalSharee } from '@/lib/api';
import { iconFor } from '@/lib/fileKinds';
import { PersonRow } from './MySharedTab';
import { PeopleDialog } from './PeopleDialog';

type Item = LocalLink & { users: LocalSharee[] };

type Dlg =
  | { kind: 'pick' }
  | { kind: 'people'; item: Item }
  | { kind: 'all' }
  | { kind: 'revoke'; message: string; run: () => Promise<void> };

function ItemName({ item }: { item: LocalLink }) {
  return (
    <span className="result-name">
      <Icon name={item.dir ? 'folder' : iconFor('', item.name)} size={18} className={item.dir ? 'icon-folder' : 'icon-file'} />
      {item.name}
    </span>
  );
}

export function LocalSharedTab({ isAdmin }: { isAdmin: boolean }) {
  const [data, setData] = useState<{ items: Item[]; all: LocalSharee[] } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [dlg, setDlg] = useState<Dlg | null>(null);

  const load = useCallback(async () => {
    try {
      const [{ links }, { users: all }] = await Promise.all([api.localLinks(), api.localShareAll()]);
      const items = await Promise.all(
        links.filter((l) => l.can_manage).map(async (l) => ({ ...l, users: (await api.localLinkShares(l.id)).users })),
      );
      setData({ items, all });
      setError(null);
    } catch (e) {
      setError(errorText(e));
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);

  const shared = data?.items.filter((i) => i.users.length > 0) ?? [];

  return (
    <>
      <section className="panel" aria-label="Local folders and files I share">
        <div className="page-head-row">
          <div>
            <h2>Folders and files I share</h2>
            <p className="muted">Each person you add can open the item and everything inside it, read-only.</p>
          </div>
          {isAdmin && (
            <button type="button" className="btn btn-primary btn-with-icon" disabled={!data} onClick={() => setDlg({ kind: 'pick' })}>
              <Icon name="folder-plus" size={16} /> Share folders
            </button>
          )}
        </div>
        {!isAdmin && <p className="muted">Only an administrator can share Local folders and files.</p>}
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}
        {!data && !error && <p className="muted">Loading…</p>}
        {data && shared.length === 0 && <p className="empty">You are not sharing any Local folder or file.</p>}
        <ul className="share-list">
          {shared.map((item) => (
            <li key={item.id} className="share-card">
              <div className="share-top">
                <ItemName item={item} />
                <button type="button" className="btn btn-quiet" onClick={() => setDlg({ kind: 'people', item })}>
                  Add people
                </button>
              </div>
              <ul className="share-list">
                {item.users.map((u) => (
                  <PersonRow
                    key={u.id}
                    p={u}
                    what={item.name}
                    onRemove={() =>
                      setDlg({
                        kind: 'revoke',
                        message: `${u.display_name} will no longer have this direct access to “${item.name}”. Their other access is not affected.`,
                        run: async () => {
                          await api.updateLocalLinkShares(item.id, item.users.filter((o) => o.id !== u.id).map((o) => o.id));
                          await load();
                        },
                      })
                    }
                  />
                ))}
              </ul>
            </li>
          ))}
        </ul>
      </section>

      <section className="panel" aria-label="All my Local folders and files">
        <div className="page-head-row">
          <div>
            <h2>All my folders and files</h2>
            <p className="muted">People who can open everything you have in Local, including what you add later.</p>
          </div>
          {isAdmin && (
            <button type="button" className="btn btn-quiet" disabled={!data} onClick={() => setDlg({ kind: 'all' })}>
              Share everything
            </button>
          )}
        </div>
        {data && data.all.length === 0 && <p className="empty">Nobody.</p>}
        <ul className="share-list">
          {data?.all.map((u) => (
            <PersonRow
              key={u.id}
              p={u}
              what="all Local folders and files"
              onRemove={() =>
                setDlg({
                  kind: 'revoke',
                  message: `${u.display_name} will lose access to everything. Items you shared with them one by one stay shared.`,
                  run: async () => {
                    await api.revokeAllLocal(u.id);
                    await load();
                  },
                })
              }
            />
          ))}
        </ul>
      </section>

      {dlg?.kind === 'pick' && (
        <Modal title="Choose a folder or file to share" onClose={() => setDlg(null)}>
          <div className="modal-body">
            <div className="picker-list">
              {data?.items.length === 0 && <p className="muted picker-note">Nothing in Local yet. Add a folder or file there first.</p>}
              {data?.items.map((item) => (
                <button key={item.id} type="button" className="picker-row" onClick={() => setDlg({ kind: 'people', item })}>
                  <Icon name={item.dir ? 'folder' : iconFor('', item.name)} size={18} />
                  <span>{item.path === '.' ? item.name : item.path}</span>
                  <Icon name="chevron" size={14} />
                </button>
              ))}
            </div>
            <div className="modal-actions">
              <button type="button" className="btn btn-quiet" onClick={() => setDlg(null)}>
                Cancel
              </button>
            </div>
          </div>
        </Modal>
      )}
      {dlg?.kind === 'people' && (
        <PeopleDialog
          title={`Share “${dlg.item.name}”`}
          confirmLabel="Share"
          already={dlg.item.users}
          onConfirm={async (ids) => {
            await api.updateLocalLinkShares(dlg.item.id, [...dlg.item.users.map((u) => u.id), ...ids]);
            await load();
          }}
          onClose={() => setDlg(null)}
        />
      )}
      {dlg?.kind === 'all' && (
        <PeopleDialog
          title="Open everything in Local to…"
          confirmLabel="Share everything"
          already={data?.all ?? []}
          onConfirm={async (ids) => {
            await api.shareAllLocal(ids);
            await load();
          }}
          onClose={() => setDlg(null)}
        />
      )}
      {dlg?.kind === 'revoke' && (
        <ConfirmDialog title="Remove access?" message={dlg.message} confirmLabel="Remove access" busyLabel="Removing…" onConfirm={dlg.run} onClose={() => setDlg(null)} />
      )}
    </>
  );
}
