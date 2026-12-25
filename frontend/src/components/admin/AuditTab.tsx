'use client';

import { useCallback, useEffect, useState } from 'react';
import { api, type AdminActivityEntry } from '@/lib/api';
import { AuditList } from './AuditList';
import { PasswordRequests } from './PasswordRequests';
import { errorText } from './shared';

export function AuditTab() {
  const [adminOnly, setAdminOnly] = useState(true);
  const [entries, setEntries] = useState<AdminActivityEntry[] | null>(null);
  const [next, setNext] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);

  const load = useCallback(async () => {
    setEntries(null);
    try {
      const r = await api.adminActivity({ admin_only: adminOnly, limit: 50 });
      setEntries(r.entries);
      setNext(r.next_before);
      setError(null);
    } catch (e) {
      setError(errorText(e, 'Could not load the audit log.'));
    }
  }, [adminOnly]);
  useEffect(() => {
    void load();
  }, [load]);

  async function more() {
    setLoadingMore(true);
    try {
      const r = await api.adminActivity({ admin_only: adminOnly, limit: 50, before: next });
      setEntries((cur) => [...(cur ?? []), ...r.entries]);
      setNext(r.next_before);
    } catch (e) {
      setError(errorText(e, 'Could not load more.'));
    } finally {
      setLoadingMore(false);
    }
  }

  return (
    <>
      <PasswordRequests />
      <section className="panel panel-wide" aria-label="Audit log">
        <div className="segmented" role="group" aria-label="Which entries">
          <button type="button" aria-pressed={adminOnly} onClick={() => setAdminOnly(true)}>
            Administrative actions
          </button>
          <button type="button" aria-pressed={!adminOnly} onClick={() => setAdminOnly(false)}>
            All activity
          </button>
        </div>
        {error ? (
          <p className="field-error" role="alert">
            {error}
          </p>
        ) : entries === null ? (
          <p className="muted" role="status">
            Loading…
          </p>
        ) : (
          <>
            <AuditList entries={entries} empty={adminOnly ? 'No administrative actions have been recorded.' : 'No activity to show.'} />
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
