'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import { Icon } from '@/components/Icon';
import { api, versionDownloadUrl, type FileItem, type FileVersion } from '@/lib/api';
import { uploadVersionAuto } from '@/lib/transfer';
import { formatBytes, formatDateTime } from '@/lib/format';
import { Modal, errorText } from './Dialogs';

type Pending = { kind: 'restore' | 'delete'; version: number } | null;

// Lists every retained version of a file, newest first, with download, restore and delete, and lets the owner upload a new version.
export function VersionHistoryDialog({
  file,
  onClose,
  onChanged,
}: {
  file: FileItem;
  onClose: () => void;
  onChanged: (updated?: FileItem) => void;
}) {
  const [versions, setVersions] = useState<FileVersion[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [pending, setPending] = useState<Pending>(null);
  const [busy, setBusy] = useState(false);
  const [progress, setProgress] = useState<number | null>(null);
  const input = useRef<HTMLInputElement>(null);

  const load = useCallback(async () => {
    try {
      setVersions((await api.versions(file.id)).versions);
      setError(null);
    } catch (e) {
      setError(errorText(e));
    }
  }, [file.id]);

  useEffect(() => {
    void load();
  }, [load]);

  async function run(fn: () => Promise<FileItem | void>) {
    setBusy(true);
    setError(null);
    try {
      const updated = await fn();
      setPending(null);
      await load();
      onChanged(updated ?? undefined);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  }

  async function upload(f: File) {
    setProgress(0);
    await run(async () => {
      try {
        const res = await uploadVersionAuto(file.id, f, { onProgress: (l, t) => setProgress(t ? l / t : 0) });
        return res.file;
      } finally {
        setProgress(null);
      }
    });
  }

  return (
    <Modal title={`Version history · ${file.name}`} onClose={onClose} wide>
      <div className="modal-body">
        <div className="versions-bar">
          <p className="muted">
            Each upload or restore adds a version. Older versions count toward your storage until the retention limit removes them.
          </p>
          <button
            type="button"
            className="btn btn-primary btn-with-icon"
            disabled={busy}
            onClick={() => input.current?.click()}
          >
            <Icon name="upload" size={16} />
            <span>Upload new version</span>
          </button>
          <input
            ref={input}
            type="file"
            hidden
            data-testid="version-input"
            onChange={(e) => {
              const f = e.target.files?.[0];
              e.target.value = '';
              if (f) void upload(f);
            }}
          />
        </div>

        {progress !== null && (
          <div className="upload-bar" role="progressbar" aria-valuenow={Math.round(progress * 100)} aria-valuemin={0} aria-valuemax={100} aria-label="Uploading new version">
            <div className="upload-fill" style={{ width: `${Math.round(progress * 100)}%` }} />
          </div>
        )}
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}

        {versions === null && !error ? (
          <p className="muted" role="status">
            Loading…
          </p>
        ) : (
          <ul className="version-list" aria-label="Versions">
            {(versions ?? []).map((v) => (
              <li key={v.version} className={`version-row${v.is_current ? ' current' : ''}`}>
                <div className="version-main">
                  <strong>Version {v.version}</strong>
                  {v.is_current && <span className="badge badge-ok">Current</span>}
                  {v.restored_from !== null && <span className="badge">Restored from v{v.restored_from}</span>}
                  <span className="muted">
                    {formatDateTime(v.created_at)} · {formatBytes(v.size_bytes)}
                  </span>
                </div>
                {pending?.version === v.version ? (
                  <div className="version-confirm" role="group" aria-label={`Confirm ${pending.kind} of version ${v.version}`}>
                    <span>
                      {pending.kind === 'restore'
                        ? `Make version ${v.version} the current content? It is copied as a new version.`
                        : `Permanently delete version ${v.version}?`}
                    </span>
                    <button type="button" className="btn btn-quiet" onClick={() => setPending(null)} disabled={busy}>
                      Cancel
                    </button>
                    <button
                      type="button"
                      className={`btn ${pending.kind === 'delete' ? 'btn-danger' : 'btn-primary'}`}
                      disabled={busy}
                      onClick={() =>
                        void run(async () =>
                          pending.kind === 'restore'
                            ? (await api.restoreVersion(file.id, v.version)).file
                            : api.deleteVersion(file.id, v.version),
                        )
                      }
                    >
                      {busy ? 'Working…' : pending.kind === 'restore' ? 'Restore' : 'Delete'}
                    </button>
                  </div>
                ) : (
                  <div className="version-actions">
                    <a
                      className="btn btn-quiet btn-with-icon"
                      href={versionDownloadUrl(file.id, v.version)}
                      download={file.name}
                      aria-label={`Download version ${v.version}`}
                    >
                      <Icon name="download" size={16} />
                      <span>Download</span>
                    </a>
                    {!v.is_current && (
                      <>
                        <button type="button" className="btn btn-quiet btn-with-icon" disabled={busy} onClick={() => setPending({ kind: 'restore', version: v.version })}>
                          <Icon name="restore" size={16} />
                          <span>Restore</span>
                        </button>
                        <button
                          type="button"
                          className="icon-btn"
                          disabled={busy}
                          aria-label={`Delete version ${v.version}`}
                          title="Delete this version"
                          onClick={() => setPending({ kind: 'delete', version: v.version })}
                        >
                          <Icon name="trash" size={18} />
                        </button>
                      </>
                    )}
                  </div>
                )}
              </li>
            ))}
          </ul>
        )}
        <div className="modal-actions">
          <button type="button" className="btn btn-quiet" onClick={onClose} data-autofocus>
            Close
          </button>
        </div>
      </div>
    </Modal>
  );
}
