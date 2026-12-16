'use client';

import { useState } from 'react';
import { useAuth } from '@/lib/auth';
import { HealthTab } from '@/components/admin/HealthTab';
import { SecurityTab } from '@/components/admin/SecurityTab';
import { AuditTab } from '@/components/admin/AuditTab';
import { UsersTab } from '@/components/admin/UsersTab';

type Tab = 'users' | 'health' | 'security' | 'audit';

// Administration: who the users are, whether they are connected, how much storage they use, and what they have been doing.
export default function AdminPage() {
  const { state } = useAuth();
  const [tab, setTab] = useState<Tab>('users');

  if (state.status !== 'authenticated') return null;
  if (state.user.role !== 'admin') {
    return (
      <>
        <header className="page-head">
          <h1>Administration</h1>
        </header>
        <section className="panel" role="alert">
          <p className="empty">This area is for administrators.</p>
        </section>
      </>
    );
  }

  return (
    <>
      <header className="page-head">
        <h1>Administration</h1>
        <p className="muted">Users, connection status, storage, server health, and a record of security events and administrative actions.</p>
      </header>
      <div className="tabs" role="tablist" aria-label="Administration">
        <button type="button" role="tab" aria-selected={tab === 'users'} className={`tab${tab === 'users' ? ' active' : ''}`} onClick={() => setTab('users')}>
          Users
        </button>
        <button type="button" role="tab" aria-selected={tab === 'health'} className={`tab${tab === 'health' ? ' active' : ''}`} onClick={() => setTab('health')}>
          Server health
        </button>
        <button type="button" role="tab" aria-selected={tab === 'security'} className={`tab${tab === 'security' ? ' active' : ''}`} onClick={() => setTab('security')}>
          Security log
        </button>
        <button type="button" role="tab" aria-selected={tab === 'audit'} className={`tab${tab === 'audit' ? ' active' : ''}`} onClick={() => setTab('audit')}>
          Audit log
        </button>
      </div>
      {tab === 'users' ? <UsersTab selfId={state.user.id} /> : tab === 'health' ? <HealthTab /> : tab === 'security' ? <SecurityTab /> : <AuditTab />}
    </>
  );
}
