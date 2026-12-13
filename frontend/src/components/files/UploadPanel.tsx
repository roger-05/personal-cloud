'use client';

import { Icon } from '@/components/Icon';
import { formatBytes } from '@/lib/format';
import type { UploadJob } from '@/lib/uploads';

export function UploadPanel({
  jobs,
  active,
  onCancel,
  onClear,
}: {
  jobs: UploadJob[];
  active: boolean;
  onCancel: (id: number) => void;
  onClear: () => void;
}) {
  if (jobs.length === 0) return null;
  const done = jobs.filter((j) => j.status === 'done').length;
  const failed = jobs.filter((j) => j.status === 'error').length;
  const heading = active
    ? `Uploading ${jobs.filter((j) => j.status === 'queued' || j.status === 'uploading').length} of ${jobs.length}…`
    : failed > 0
      ? `${done} uploaded, ${failed} failed`
      : `${done} upload${done === 1 ? '' : 's'} complete`;

  return (
    <section className="upload-panel" aria-label="Uploads">
      <header className="upload-head">
        <strong role="status">{heading}</strong>
        {!active && (
          <button type="button" className="icon-btn" onClick={onClear} aria-label="Dismiss upload list">
            <Icon name="close" size={18} />
          </button>
        )}
      </header>
      <ul className="upload-list">
        {jobs.map((j) => {
          const pct = j.size > 0 ? Math.round((j.loaded / j.size) * 100) : j.status === 'done' ? 100 : 0;
          return (
            <li key={j.id} className={`upload-row upload-${j.status}`}>
              <div className="upload-line">
                <span className="upload-name" title={j.name}>
                  {j.name}
                </span>
                {(j.status === 'queued' || j.status === 'uploading') && (
                  <button type="button" className="icon-btn icon-btn-sm" onClick={() => onCancel(j.id)} aria-label={`Cancel upload of ${j.name}`}>
                    <Icon name="close" size={16} />
                  </button>
                )}
                {j.status === 'done' && <Icon name="check" size={18} className="upload-ok" />}
                {j.status === 'error' && <Icon name="alert" size={18} className="upload-bad" />}
              </div>
              {j.status === 'uploading' || j.status === 'queued' ? (
                <>
                  <div
                    className="upload-bar"
                    role="progressbar"
                    aria-label={`Uploading ${j.name}`}
                    aria-valuemin={0}
                    aria-valuemax={100}
                    aria-valuenow={pct}
                  >
                    <div className="upload-fill" style={{ width: `${pct}%` }} />
                  </div>
                  <span className="upload-meta muted">
                    {j.status === 'queued'
                      ? 'Waiting…'
                      : pct === 100
                        ? 'Finishing upload…'
                        : `${formatBytes(j.loaded)} of ${formatBytes(j.size)} · ${pct}%`}
                  </span>
                </>
              ) : (
                <span className={`upload-meta${j.status === 'error' ? ' upload-bad' : ' muted'}`}>
                  {j.status === 'done' && (j.result && j.result.name !== j.name ? `Saved as “${j.result.name}”` : formatBytes(j.size))}
                  {j.status === 'error' && j.error}
                  {j.status === 'cancelled' && 'Cancelled'}
                </span>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}
