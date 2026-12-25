'use client';

import { useCallback, useEffect, useState } from 'react';
import { api, type PasswordResetRequest } from '@/lib/api';
import { formatDateTime, formatRelative } from '@/lib/format';
import { errorText } from './shared';

export function PasswordRequests() {
  const [requests, setRequests] = useState<PasswordResetRequest[]>([]);
  const [issued, setIssued] = useState<{ email: string; password: string; expires: string } | null>(null);
  const [error, setError] = useState('');

  const load = useCallback(async () => {
    try {
      setRequests((await api.adminPasswordResets()).requests);
    } catch (e) {
      setError(errorText(e, 'Could not load password requests.'));
    }
  }, []);

  useEffect(() => {
    void load();
    const t = setInterval(() => void load(), 15_000);
    return () => clearInterval(t);
  }, [load]);

  async function run(fn: () => Promise<void>) {
    setError('');
    try {
      await fn();
      await load();
    } catch (e) {
      setError(errorText(e, 'That did not work.'));
    }
  }

  return (
    <section className="panel panel-wide" aria-label="Password requests">
      <h2>Password requests</h2>
      {error && (
        <p className="field-error" role="alert">
          {error}
        </p>
      )}
      {issued && (
        <p className="notice" role="status">
          Temporary password for {issued.email}: <code>{issued.password}</code>. Valid until {formatDateTime(issued.expires)}. It is shown only now.
        </p>
      )}
      {requests.length === 0 ? (
        <p className="empty">No pending requests.</p>
      ) : (
        <>
          <p className="muted">Anyone can send a request for any address. Confirm it is really them before generating a password.</p>
          <ul className="activity-list">
            {requests.map((r) => (
              <li key={r.user_id}>
                <span className="dot" aria-hidden="true" />
                <span>
                  {r.display_name} ({r.email}) · asked {formatRelative(r.requested_at)}
                  {r.expires_at && (new Date(r.expires_at) > new Date() ? ' · password issued' : ' · password expired')}
                </span>
                <span className="actions">
                  <button
                    type="button"
                    className="btn"
                    onClick={() =>
                      void run(async () => {
                        const t = await api.adminTempPassword(r.user_id);
                        setIssued({ email: r.email, password: t.temporary_password, expires: t.expires_at });
                      })
                    }
                  >
                    Generate password
                  </button>{' '}
                  <button type="button" className="btn btn-quiet" onClick={() => void run(() => api.adminDismissReset(r.user_id))}>
                    Dismiss
                  </button>
                </span>
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  );
}
