'use client';

import { useCallback, useEffect, useState } from 'react';
import { Icon } from '@/components/Icon';
import { ConfirmDialog } from '@/components/files/Dialogs';
import { api, ApiError, type TrashEntry } from '@/lib/api';
import { iconFor } from '@/lib/fileKinds';
import { formatBytes, formatDateTime, formatRelative } from '@/lib/format';
import { useStorage } from '@/lib/storage';

type Confirm = { type: 'purge'; entry: TrashEntry } | { type: 'empty' } | null;

export default function TrashPage() {
  const { refresh: refreshUsage } = useStorage();
  const [entries, setEntries] = useState<TrashEntry[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [confirm, setConfirm] = useState<Confirm>(null);

  const load = useCallback(async () => {
    try {
      setEntries((await api.trash()).entries);
      setError(null);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : 'Could not load the trash.');
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);

  async function restore(entry: TrashEntry) {
    setBusyId(entry.id);
    setNotice(null);
    try {
      const { restored } = await api.restoreTrash(entry.kind, entry.id);
      const extra = [
        restored.relocated ? 'its original folder no longer exists, so it was put in My files' : '',
        restored.renamed ? 'the name was already taken, so it was renamed' : '',
      ].filter(Boolean);
      setNotice(`Restored “${restored.name}”${extra.length ? ` (${extra.join('; ')})` : ''}.`);
      await load();
    } catch (e) {
      setError(e instanceof ApiError ? e.message : 'Could not restore this item.');
    } finally {
      setBusyId(null);
    }
  }

  const total = entries?.reduce((n, e) => n + e.size_bytes, 0) ?? 0;

  return (
    <>
      <header className="page-head page-head-row">
        <div>
          <h1>Trash</h1>
          <p className="muted">
            Deleted items stay here, and keep counting toward your storage, until you delete them for good
            {entries?.some((e) => e.purge_at) ? ' or they expire' : ''}.
          </p>
        </div>
        <button
          type="button"
          className="btn btn-danger btn-with-icon"
          disabled={!entries || entries.length === 0}
          onClick={() => setConfirm({ type: 'empty' })}
        >
          <Icon name="trash" size={16} />
          <span>Empty trash</span>
        </button>
      </header>

      {notice && (
        <p className="notice" role="status">
          {notice}
        </p>
      )}
      <section className="panel" aria-label="Deleted items">
        {error ? (
          <p className="field-error" role="alert">{error}</p>
        ) : entries === null ? (
          <p className="muted" role="status">Loading…</p>
        ) : entries.length === 0 ? (
          <p className="empty">The trash is empty.</p>
        ) : (
          <>
            <p className="muted trash-summary">
              {entries.length} {entries.length === 1 ? 'item' : 'items'} · {formatBytes(total)}
            </p>
            <ul className="result-list">
              {entries.map((e) => (
                <li key={`${e.kind}:${e.id}`} className="result-row">
                  <span className="result-main static">
                    <Icon name={e.kind === 'folder' ? 'folder' : iconFor(e.mime_type ?? '', e.name)} size={22} className={e.kind === 'folder' ? 'icon-folder' : 'icon-file'} />
                    <span className="result-text">
                      <span className="result-name" title={e.name}>{e.name}</span>
                      <span className="muted result-sub">
                        {e.kind === 'folder' ? `${e.file_count} ${e.file_count === 1 ? 'file' : 'files'} · ` : ''}
                        {formatBytes(e.size_bytes)} · from {e.original_path}
                      </span>
                    </span>
                  </span>
                  <span className="result-path muted" title={formatDateTime(e.deleted_at)}>
                    Deleted {formatRelative(e.deleted_at)}
                    {e.purge_at && <> · removed {formatRelative(e.purge_at)}</>}
                  </span>
                  <span className="result-actions">
                    <button type="button" className="btn btn-quiet btn-with-icon" disabled={busyId === e.id} onClick={() => void restore(e)}>
                      <Icon name="restore" size={16} />
                      <span>{busyId === e.id ? 'Restoring…' : 'Restore'}</span>
                    </button>
                    <button type="button" className="btn btn-quiet danger-text" disabled={busyId === e.id} onClick={() => setConfirm({ type: 'purge', entry: e })}>
                      Delete forever
                    </button>
                  </span>
                </li>
              ))}
            </ul>
          </>
        )}
      </section>

      {confirm?.type === 'purge' && (
        <ConfirmDialog
          title="Delete forever?"
          message={
            <>
              “{confirm.entry.name}”{confirm.entry.kind === 'folder' ? ' and everything in it' : ''} will be permanently deleted, including every
              earlier version, and its share links will stop working. This cannot be undone.
            </>
          }
          confirmLabel="Delete forever"
          busyLabel="Deleting…"
          onConfirm={async () => {
            await api.purgeTrash(confirm.entry.kind, confirm.entry.id);
            setNotice(`Permanently deleted “${confirm.entry.name}”.`);
            await Promise.all([load(), refreshUsage()]);
          }}
          onClose={() => setConfirm(null)}
        />
      )}
      {confirm?.type === 'empty' && (
        <ConfirmDialog
          title="Empty the trash?"
          message={<>Everything in the trash will be permanently deleted, including earlier versions. This cannot be undone.</>}
          confirmLabel="Empty trash"
          busyLabel="Deleting…"
          onConfirm={async () => {
            const { deleted } = await api.emptyTrash();
            setNotice(`Permanently deleted ${deleted} ${deleted === 1 ? 'item' : 'items'}.`);
            await Promise.all([load(), refreshUsage()]);
          }}
          onClose={() => setConfirm(null)}
        />
      )}
    </>
  );
}
