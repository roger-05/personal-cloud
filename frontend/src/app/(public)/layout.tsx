import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import { Icon } from '@/components/Icon';
import { ThemeToggle } from '@/components/ThemeToggle';

export const metadata: Metadata = {
  title: 'Shared file',
  robots: { index: false, follow: false, nocache: true },
  referrer: 'no-referrer',
};

export default function PublicLayout({ children }: { children: ReactNode }) {
  return (
    <div className="public-shell">
      <header className="public-top">
        <span className="public-brand">
          <Icon name="cloud" size={22} />
          Personal Cloud
        </span>
        <ThemeToggle />
      </header>
      <main className="public-main">{children}</main>
    </div>
  );
}
