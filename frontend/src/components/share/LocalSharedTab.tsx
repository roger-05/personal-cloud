'use client';

import { useCallback, useEffect, useState } from 'react';
import { Icon } from '@/components/Icon';
import { LocalAccessDialog } from '@/components/linked/LocalAccessDialog';
import { api, type LocalLink } from '@/lib/api';
import { iconFor } from '@/lib/fileKinds';
import { formatBytes } from '@/lib/format';
import { errorText } from '@/components/files/Dialogs';

export function LocalSharedTab() {
  const [links, setLinks] = useState<LocalLink[]>([]);
  const [manage, setManage] = useState<LocalLink | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);

  const load = useCallback(async () => {
    try {
      setLinks((await api.localLinks()).links);
      setError(null);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  return (
    <>
      <section className="panel" aria-label="Local links">
        <div className="page-head-row">
          <div>
            <h2>Local folders and files</h2>
            <p className="muted">Manage who can access each linked item. Access is private unless you share it.</p>
          </div>
        </div>
        {error && <p className="field-error" role="alert">{error}</p>}
        {loading && <p className="muted" role="status">Loading…</p>}
        {!loading && links.length === 0 && <p className="empty">There are no Local folders or files to share.</p>}
        <ul className="share-list">
          {links.map((link) => (
            <li key={link.id} className="share-card">
              <div className="share-top">
                <span className="result-name">
                  <Icon
                    name={link.dir ? 'folder' : iconFor('', link.name)}
                    size={18}
                    className={link.dir ? 'icon-folder' : 'icon-file'}
                  />
                  {link.name}
                </span>
                {link.can_manage ? (
                  <button type="button" className="btn btn-quiet" onClick={() => setManage(link)}>
                    Manage access
                  </button>
                ) : (
                  <span className="muted">Shared with you</span>
                )}
              </div>
              <p className="muted">
                {!link.available
                  ? 'Source unavailable'
                  : link.path === '.'
                    ? 'Server root'
                    : `/${link.path}`}
                {link.available && !link.dir ? ` · ${formatBytes(link.size_bytes)}` : ''}
              </p>
            </li>
          ))}
        </ul>
      </section>
      {manage && (
        <LocalAccessDialog
          link={manage}
          onSaved={load}
          onClose={() => setManage(null)}
        />
      )}
    </>
  );
}
