'use client';

import { useEffect, useState, type ReactNode } from 'react';
import { usePathname, useRouter } from 'next/navigation';
import { Icon } from '@/components/Icon';
import { Sidebar } from '@/components/Sidebar';
import { ThemeToggle } from '@/components/ThemeToggle';
import { useAuth } from '@/lib/auth';
import { StorageProvider } from '@/lib/storage';

export default function AppLayout({ children }: { children: ReactNode }) {
  const { state } = useAuth();
  const router = useRouter();
  const pathname = usePathname();
  const [navOpen, setNavOpen] = useState(false);

  // UX guard only: the backend independently enforces authentication on every API call.
  useEffect(() => {
    if (state.status === 'anonymous') router.replace('/login');
  }, [state.status, router]);

  useEffect(() => {
    setNavOpen(false);
  }, [pathname]);

  if (state.status !== 'authenticated') {
    return (
      <div className="splash" role="status">
        <Icon name="cloud" size={36} />
        <span>Loading…</span>
      </div>
    );
  }

  return (
    <StorageProvider>
    <div className="shell">
      <Sidebar open={navOpen} onNavigate={() => setNavOpen(false)} />
      {navOpen && <div className="scrim" onClick={() => setNavOpen(false)} aria-hidden="true" />}

      <div className="main">
        <header className="topbar">
          <button
            type="button"
            className="icon-btn menu-btn"
            onClick={() => setNavOpen((v) => !v)}
            aria-label="Toggle navigation"
            aria-expanded={navOpen}
          >
            <Icon name="menu" />
          </button>
          <span className="topbar-spacer" />
          <ThemeToggle />
        </header>
        <main className="content">{children}</main>
      </div>
    </div>
    </StorageProvider>
  );
}
