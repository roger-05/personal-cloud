'use client';

import { useCallback, useEffect, useState } from 'react';
import { Icon } from '@/components/Icon';
import { api, ApiError, type ActivityEntry } from '@/lib/api';
import { activityIcon, describeActivity, describeActor } from '@/lib/activity';
import { formatDateTime, formatRelative } from '@/lib/format';

const FILTERS = [
  { value: '', label: 'Everything' },
  { value: 'file', label: 'Files' },
  { value: 'folder', label: 'Folders' },
  { value: 'share', label: 'Sharing' },
];

export default function ActivityPage() {
  const [type, setType] = useState('');
  const [entries, setEntries] = useState<ActivityEntry[] | null>(null);
  const [next, setNext] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);

  const load = useCallback(async () => {
    setEntries(null);
    try {
      const r = await api.activity({ type: type || undefined, limit: 50 });
      setEntries(r.entries);
      setNext(r.next_before);
      setError(null);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : 'Could not load activity.');
    }
  }, [type]);
  useEffect(() => {
    void load();
  }, [load]);

  async function more() {
    setLoadingMore(true);
    try {
      const r = await api.activity({ type: type || undefined, limit: 50, before: next });
      setEntries((cur) => [...(cur ?? []), ...r.entries]);
      setNext(r.next_before);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : 'Could not load more activity.');
    } finally {
      setLoadingMore(false);
    }
  }

  return (
    <>
      <header className="page-head">
        <h1>Activity</h1>
        <p className="muted">A record of uploads, downloads, changes, deletions and sharing. Older entries are removed automatically.</p>
      </header>
      <div className="tabs" role="tablist" aria-label="Filter activity">
        {FILTERS.map((f) => (
          <button key={f.value} type="button" role="tab" aria-selected={type === f.value} className={`tab${type === f.value ? ' active' : ''}`} onClick={() => setType(f.value)}>
            {f.label}
          </button>
        ))}
      </div>
      <section className="panel" aria-label="Activity log">
        {error ? (
          <p className="field-error" role="alert">{error}</p>
        ) : entries === null ? (
          <p className="muted" role="status">Loading…</p>
        ) : entries.length === 0 ? (
          <p className="empty">No activity to show.</p>
        ) : (
          <>
            <ul className="activity-list">
              {entries.map((e) => (
                <li key={e.id}>
                  <Icon name={activityIcon(e.event)} size={18} />
                  <span>
                    {describeActivity(e)}
                    {describeActor(e) && <span className="muted"> · {describeActor(e)}</span>}
                  </span>
                  <time className="muted" dateTime={e.created_at} title={formatDateTime(e.created_at)}>
                    {formatRelative(e.created_at)}
                  </time>
                </li>
              ))}
            </ul>
            {next > 0 && (
              <button type="button" className="btn btn-quiet load-more" onClick={() => void more()} disabled={loadingMore}>
                {loadingMore ? 'Loading…' : 'Load more'}
              </button>
            )}
          </>
        )}
      </section>
    </>
  );
}
