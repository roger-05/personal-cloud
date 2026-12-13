'use client';

import { useCallback, useEffect, useState } from 'react';
import { CopyButton } from '@/components/CopyButton';
import { Icon } from '@/components/Icon';
import { ConfirmDialog } from '@/components/files/Dialogs';
import { ShareDialog, ShareStatusBadge } from '@/components/files/ShareDialog';
import { api, ApiError, type ActivityEntry, type Share } from '@/lib/api';
import { activityIcon, describeActivity } from '@/lib/activity';
import { iconFor } from '@/lib/fileKinds';
import { formatBytes, formatDateTime, formatRelative } from '@/lib/format';

type Tab = 'active' | 'inactive' | 'all';

export default function SharedPage() {
  const [shares, setShares] = useState<Share[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [tab, setTab] = useState<Tab>('active');
  const [manage, setManage] = useState<Share | null>(null);
  const [revoke, setRevoke] = useState<Share | null>(null);
  const [open, setOpen] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setShares((await api.shares()).shares);
      setError(null);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : 'Could not load your shared files.');
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);

  const shown = (shares ?? []).filter((s) => (tab === 'all' ? true : tab === 'active' ? s.status === 'active' : s.status !== 'active'));
  const count = (t: Tab) => (shares ?? []).filter((s) => (t === 'all' ? true : t === 'active' ? s.status === 'active' : s.status !== 'active')).length;

  return (
    <>
      <header className="page-head">
        <h1>Shared files</h1>
        <p className="muted">Links you have created. Anyone holding an active link can open the file, so revoke links you no longer need.</p>
      </header>

      <div className="tabs" role="tablist" aria-label="Link status">
        {(['active', 'inactive', 'all'] as Tab[]).map((t) => (
          <button key={t} type="button" role="tab" aria-selected={tab === t} className={`tab${tab === t ? ' active' : ''}`} onClick={() => setTab(t)}>
            {t === 'active' ? 'Active' : t === 'inactive' ? 'Expired & revoked' : 'All'}
            {shares && <span className="tab-count">{count(t)}</span>}
          </button>
        ))}
      </div>

      <section className="panel" aria-label="Shared files">
        {error ? (
          <p className="field-error" role="alert">{error}</p>
        ) : shares === null ? (
          <p className="muted" role="status">Loading…</p>
        ) : shown.length === 0 ? (
          <p className="empty">
            {tab === 'active' ? 'You have no active links. Share a file from the Files page.' : 'Nothing to show here.'}
          </p>
        ) : (
          <ul className="result-list">
            {shown.map((s) => (
              <li key={s.id} className="share-card">
                <div className="result-row">
                  <span className="result-main static">
                    <Icon name={iconFor(s.mime_type, s.file_name)} size={22} className="icon-file" />
                    <span className="result-text">
                      <span className="result-name" title={s.file_name}>{s.file_name}</span>
                      <span className="muted result-sub">
                        {formatBytes(s.file_size_bytes)} · created {formatRelative(s.created_at)} ·{' '}
                        {s.expires_at ? (s.status === 'expired' ? `expired ${formatRelative(s.expires_at)}` : `expires ${formatRelative(s.expires_at)}`) : 'never expires'}
                      </span>
                    </span>
                  </span>
                  <span className="result-path">
                    <ShareStatusBadge share={s} />
                    {s.has_password && (
                      <span className="badge" title="Protected by a password">
                        <Icon name="lock" size={12} /> Password
                      </span>
                    )}
                    {!s.allow_download && <span className="badge">View only</span>}
                  </span>
                  <span className="result-actions">
                    {s.status === 'active' && <CopyButton text={s.url} />}
                    {s.status !== 'revoked' && (
                      <button type="button" className="btn btn-quiet" onClick={() => setManage(s)}>
                        Manage
                      </button>
                    )}
                    {s.status !== 'revoked' && (
                      <button type="button" className="btn btn-quiet danger-text" onClick={() => setRevoke(s)}>
                        Revoke
                      </button>
                    )}
                  </span>
                </div>
                <div className="share-stats">
                  <span className="muted">
                    Opened {s.access_count} × · downloaded {s.download_count} ×
                    {s.last_accessed_at ? ` · last ${formatRelative(s.last_accessed_at)}` : ' · never accessed'}
                  </span>
                  <button type="button" className="btn btn-quiet" aria-expanded={open === s.id} onClick={() => setOpen(open === s.id ? null : s.id)}>
                    {open === s.id ? 'Hide activity' : 'Show activity'}
                  </button>
                </div>
                {open === s.id && <ShareActivity shareId={s.id} />}
              </li>
            ))}
          </ul>
        )}
      </section>

      {manage && (
        <ShareDialog
          fileId={manage.file_id}
          fileName={manage.file_name}
          onClose={() => {
            setManage(null);
            void load();
          }}
        />
      )}
      {revoke && (
        <ConfirmDialog
          title="Revoke this link?"
          message={<>The link to “{revoke.file_name}” will stop working for everyone straight away. The file itself is not affected.</>}
          confirmLabel="Revoke link"
          busyLabel="Revoking…"
          onConfirm={async () => {
            await api.revokeShare(revoke.id);
            await load();
          }}
          onClose={() => setRevoke(null)}
        />
      )}
    </>
  );
}

function ShareActivity({ shareId }: { shareId: string }) {
  const [entries, setEntries] = useState<ActivityEntry[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    api
      .activity({ share_id: shareId, limit: 25 })
      .then((r) => setEntries(r.entries))
      .catch((e) => setError(e instanceof ApiError ? e.message : 'Could not load activity.'));
  }, [shareId]);
  if (error) return <p className="field-error" role="alert">{error}</p>;
  if (!entries) return <p className="muted" role="status">Loading…</p>;
  if (entries.length === 0) return <p className="muted">No activity yet.</p>;
  return (
    <ul className="activity-list compact" aria-label="Link activity">
      {entries.map((e) => (
        <li key={e.id}>
          <Icon name={activityIcon(e.event)} size={16} />
          <span>{describeActivity(e)}</span>
          <time className="muted" dateTime={e.created_at} title={formatDateTime(e.created_at)}>
            {formatRelative(e.created_at)}
          </time>
        </li>
      ))}
    </ul>
  );
}
