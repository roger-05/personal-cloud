'use client';

import { useState } from 'react';
import { useAuth } from '@/lib/auth';
import { AdminSharingTab } from '@/components/share/AdminSharingTab';
import { KeyTab } from '@/components/share/KeyTab';
import { MySharedTab } from '@/components/share/MySharedTab';
import { WithMeTab } from '@/components/share/WithMeTab';

type Tab = 'mine' | 'with-me' | 'key' | 'admin';

// Your files are private. This is where you choose who else may open them, and where you find what others have opened to you.
export default function SharePage() {
  const { state } = useAuth();
  const [tab, setTab] = useState<Tab>('mine');
  if (state.status !== 'authenticated') return null;
  const isAdmin = state.user.role === 'admin';
  const tabs: Array<[Tab, string]> = [
    ['mine', 'My shared folders'],
    ['with-me', 'Shared with me'],
    ['key', 'Share key'],
    ...(isAdmin ? ([['admin', 'Admin view']] as Array<[Tab, string]>) : []),
  ];

  return (
    <>
      <header className="page-head">
        <h1>Share</h1>
        <p className="muted">Your files are private by default. Nobody, including administrators, can open them unless you share a folder or give out your key.</p>
      </header>
      <div className="tabs" role="tablist" aria-label="Sharing">
        {tabs.map(([id, label]) => (
          <button key={id} type="button" role="tab" aria-selected={tab === id} className={`tab${tab === id ? ' active' : ''}`} onClick={() => setTab(id)}>
            {label}
          </button>
        ))}
      </div>
      {tab === 'mine' ? <MySharedTab /> : tab === 'with-me' ? <WithMeTab /> : tab === 'key' ? <KeyTab /> : <AdminSharingTab selfId={state.user.id} />}
    </>
  );
}
