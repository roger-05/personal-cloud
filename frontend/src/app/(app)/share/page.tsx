'use client';

import { useState } from 'react';
import { useAuth } from '@/lib/auth';
import { AdminSharingTab } from '@/components/share/AdminSharingTab';
import { KeyTab } from '@/components/share/KeyTab';
import { LocalSharedTab } from '@/components/share/LocalSharedTab';
import { MySharedTab } from '@/components/share/MySharedTab';
import { WithMeTab } from '@/components/share/WithMeTab';

type Tab = 'mine' | 'with-me' | 'key' | 'admin';

export default function SharePage() {
  const { state } = useAuth();
  const [source, setSource] = useState<'cloud' | 'local'>('cloud');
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
        <p className="muted">Choose Cloud or Local to manage access to your folders and linked files.</p>
      </header>
      <div className="tabs" role="tablist" aria-label="Share source">
        {(['cloud', 'local'] as const).map((id) => (
          <button
            key={id}
            type="button"
            role="tab"
            aria-selected={source === id}
            className={`tab${source === id ? ' active' : ''}`}
            onClick={() => setSource(id)}
          >
            {id === 'cloud' ? 'Cloud' : 'Local'}
          </button>
        ))}
      </div>
      {source === 'local' ? (
        <LocalSharedTab isAdmin={isAdmin} />
      ) : (
        <>
          <div className="tabs" role="tablist" aria-label="Cloud sharing">
            {tabs.map(([id, label]) => (
              <button key={id} type="button" role="tab" aria-selected={tab === id} className={`tab${tab === id ? ' active' : ''}`} onClick={() => setTab(id)}>
                {label}
              </button>
            ))}
          </div>
          {tab === 'mine' ? <MySharedTab /> : tab === 'with-me' ? <WithMeTab /> : tab === 'key' ? <KeyTab /> : <AdminSharingTab selfId={state.user.id} />}
        </>
      )}
    </>
  );
}
