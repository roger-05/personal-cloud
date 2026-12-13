'use client';

import { useCallback, useEffect, useState } from 'react';
import { api, ApiError, type AuditEntry } from '@/lib/api';
import { AUDIT_FILTERS, describeAudit } from '@/lib/audit';
import { formatDateTime, formatRelative } from '@/lib/format';

export function SecurityTab() {
  const [filter, setFilter] = useState('');
  const [failedOnly, setFailedOnly] = useState(false);
  const [entries, setEntries] = useState<AuditEntry[] | null>(null);
  const [next, setNext] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const [more, setMore] = useState(false);

  const load = useCallback(async () => {
    try {
      const r = await api.adminAudit({ event: filter || undefined, success: failedOnly ? false : undefined, limit: 50 });
      setEntries(r.entries);
      setNext(r.next);
      setError(null);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : 'Could not load the security log.');
    }
  }, [filter, failedOnly]);

  useEffect(() => {
    setEntries(null);
    void load();
  }, [load]);

  async function loadMore() {
    setMore(true);
    try {
      const r = await api.adminAudit({ event: filter || undefined, success: failedOnly ? false : undefined, before: next, limit: 50 });
      setEntries((cur) => [...(cur ?? []), ...r.entries]);
      setNext(r.next);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : 'Could not load more.');
    } finally {
      setMore(false);
    }
  }

  return (
    <section className="panel panel-wide" aria-label="Security log">
      <div className="page-head-row">
        <h2>Security log</h2>
        <div>
          <label>
            <span className="sr-only">Show</span>
            <select value={filter} onChange={(e) => setFilter(e.target.value)}>
              {AUDIT_FILTERS.map((f) => (
                <option key={f.value} value={f.value}>
                  {f.label}
                </option>
              ))}
            </select>
          </label>{' '}
          <label>
            <input type="checkbox" checked={failedOnly} onChange={(e) => setFailedOnly(e.target.checked)} /> Failures only
          </label>
        </div>
      </div>
      {error ? (
        <p className="field-error" role="alert">
          {error}
        </p>
      ) : entries === null ? (
        <p className="muted" role="status">
          Loading…
        </p>
      ) : entries.length === 0 ? (
        <p className="empty">Nothing recorded yet.</p>
      ) : (
        <>
          <ul className="activity-list">
            {entries.map((e) => (
              <li key={e.id}>
                <span className={`dot ${e.success ? 'dot-ok' : ''}`} aria-hidden="true" />
                <span>
                  {describeAudit(e)}
                  {e.ip && <span className="muted"> · {e.ip}</span>}
                </span>
                <time className="muted" dateTime={e.at} title={formatDateTime(e.at)}>
                  {formatRelative(e.at)}
                </time>
              </li>
            ))}
          </ul>
          {next > 0 && (
            <p>
              <button type="button" className="btn" onClick={() => void loadMore()} disabled={more}>
                {more ? 'Loading…' : 'Older entries'}
              </button>
            </p>
          )}
        </>
      )}
    </section>
  );
}
