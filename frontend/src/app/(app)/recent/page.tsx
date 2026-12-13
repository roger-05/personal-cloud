'use client';

import Link from 'next/link';
import { useCallback, useEffect, useState } from 'react';
import { Icon } from '@/components/Icon';
import { toFileItem, useFileDialogs } from '@/components/files/useFileDialogs';
import { api, ApiError, downloadUrl, type SearchItem } from '@/lib/api';
import { iconFor } from '@/lib/fileKinds';
import { formatBytes, formatRelative } from '@/lib/format';

export default function RecentPage() {
  const [items, setItems] = useState<SearchItem[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setItems((await api.recent(50)).items);
      setError(null);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : 'Could not load recent files.');
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);

  const dialogs = useFileDialogs(() => void load());

  return (
    <>
      <header className="page-head">
        <h1>Recent files</h1>
        <p className="muted">The files you changed most recently, newest first.</p>
      </header>
      <section className="panel" aria-label="Recent files">
        {error ? (
          <p className="field-error" role="alert">
            {error}{' '}
            <button type="button" className="btn btn-quiet" onClick={() => void load()}>
              Try again
            </button>
          </p>
        ) : items === null ? (
          <p className="muted" role="status">Loading…</p>
        ) : items.length === 0 ? (
          <p className="empty">Nothing here yet. Files you upload or change will appear here.</p>
        ) : (
          <ul className="result-list">
            {items.map((it) => (
              <li key={it.id} className="result-row">
                <button type="button" className="result-main" onClick={() => dialogs.open('preview', toFileItem(it))}>
                  <Icon name={iconFor(it.mime_type, it.name)} size={22} className="icon-file" />
                  <span className="result-text">
                    <span className="result-name" title={it.name}>{it.name}</span>
                    <span className="muted result-sub">
                      {formatBytes(it.size_bytes)} · modified {formatRelative(it.updated_at)}
                    </span>
                  </span>
                </button>
                <Link className="result-path muted" href={it.parent_id ? `/files/${it.parent_id}` : '/files'} title="Open the containing folder">
                  {it.path}
                </Link>
                <span className="result-actions">
                  <a className="icon-btn" href={downloadUrl(it.id)} download={it.name} aria-label={`Download ${it.name}`} title="Download">
                    <Icon name="download" size={18} />
                  </a>
                  <button type="button" className="icon-btn" aria-label={`Share ${it.name}`} title="Share" onClick={() => dialogs.open('share', toFileItem(it))}>
                    <Icon name="link" size={18} />
                  </button>
                  <button type="button" className="icon-btn" aria-label={`Version history of ${it.name}`} title="Version history" onClick={() => dialogs.open('versions', toFileItem(it))}>
                    <Icon name="history" size={18} />
                  </button>
                </span>
              </li>
            ))}
          </ul>
        )}
      </section>
      {dialogs.node}
    </>
  );
}
