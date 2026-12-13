'use client';

import { useEffect, useState } from 'react';
import { api, type Readiness } from '@/lib/api';
import Link from 'next/link';
import { StorageMeter } from '@/components/StorageMeter';
import { useAuth } from '@/lib/auth';
import { useStorage } from '@/lib/storage';

type Health = { status: 'checking' } | { status: 'ok'; info: Readiness } | { status: 'down' };

export default function DashboardPage() {
  const { state } = useAuth();
  const { usage } = useStorage();
  const [health, setHealth] = useState<Health>({ status: 'checking' });

  useEffect(() => {
    let cancelled = false;
    api
      .ready()
      .then((info) => {
        if (!cancelled) setHealth({ status: 'ok', info });
      })
      .catch(() => {
        if (!cancelled) setHealth({ status: 'down' });
      });
    return () => {
      cancelled = true;
    };
  }, []);

  if (state.status !== 'authenticated') return null;
  const { user } = state;
  const firstName = user.display_name.split(' ')[0];

  return (
    <>
      <header className="page-head">
        <h1>Welcome back, {firstName}</h1>
        <p className="muted">You are signed in to your Personal Cloud.</p>
      </header>

      <div className="grid">
        <section className="panel" aria-labelledby="account-h">
          <h2 id="account-h">Account</h2>
          <dl className="kv">
            <dt>Name</dt>
            <dd>{user.display_name}</dd>
            <dt>Email</dt>
            <dd>{user.email}</dd>
            <dt>Role</dt>
            <dd>
              <span className={`badge${user.role === 'admin' ? ' badge-admin' : ''}`}>
                {user.role === 'admin' ? 'Administrator' : 'User'}
              </span>
            </dd>
            <dt>Member since</dt>
            <dd>{new Date(user.created_at).toLocaleDateString(undefined, { dateStyle: 'long' })}</dd>
          </dl>
        </section>

        <section className="panel" aria-labelledby="server-h">
          <h2 id="server-h">Server</h2>
          <dl className="kv">
            <dt>API</dt>
            <dd>
              <StatusDot ok={health.status === 'ok'} pending={health.status === 'checking'} />
              {health.status === 'ok' ? 'Online' : health.status === 'checking' ? 'Checking…' : 'Unreachable'}
            </dd>
            <dt>Database</dt>
            <dd>
              <StatusDot ok={health.status === 'ok' && health.info.database === 'ok'} pending={health.status === 'checking'} />
              {health.status === 'ok' && health.info.database === 'ok'
                ? 'Connected'
                : health.status === 'checking'
                  ? 'Checking…'
                  : 'Unavailable'}
            </dd>
            <dt>Version</dt>
            <dd>{health.status === 'ok' ? health.info.version : '—'}</dd>
          </dl>
        </section>

        <section className="panel panel-wide" aria-labelledby="storage-h">
          <h2 id="storage-h">Storage</h2>
          <StorageMeter />
          <dl className="kv">
            <dt>Files</dt>
            <dd>{usage ? usage.file_count.toLocaleString() : '—'}</dd>
            <dt>Folders</dt>
            <dd>{usage ? usage.folder_count.toLocaleString() : '—'}</dd>
          </dl>
          <Link href="/files" className="btn btn-primary btn-link">
            Open My files
          </Link>
        </section>
      </div>
    </>
  );
}

function StatusDot({ ok, pending }: { ok: boolean; pending: boolean }) {
  return <span className={`dot${pending ? ' dot-pending' : ok ? ' dot-ok' : ' dot-bad'}`} aria-hidden="true" />;
}
