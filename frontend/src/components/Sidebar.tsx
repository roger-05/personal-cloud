'use client';

import Link from 'next/link';
import { usePathname } from 'next/navigation';
import { useAuth } from '@/lib/auth';
import { Icon, type IconName } from './Icon';
import { StorageMeter } from './StorageMeter';

interface NavItem {
  href: string;
  label: string;
  icon: IconName;
  adminOnly?: boolean;
}

const NAV: NavItem[] = [
  { href: '/', label: 'Dashboard', icon: 'grid' },
  { href: '/files', label: 'Cloud', icon: 'folder' },
  { href: '/linked', label: 'Local', icon: 'folder' },
  { href: '/recent', label: 'Recent', icon: 'clock' },
  { href: '/search', label: 'Search', icon: 'search' },
  { href: '/share', label: 'Share', icon: 'users' },
  { href: '/shared', label: 'Links', icon: 'link' },
  { href: '/activity', label: 'Activity', icon: 'activity' },
  { href: '/trash', label: 'Trash', icon: 'trash' },
  { href: '/settings', label: 'Settings', icon: 'sliders' },
  { href: '/admin', label: 'Administration', icon: 'shield', adminOnly: true },
];

export function Sidebar({ open, onNavigate }: { open: boolean; onNavigate: () => void }) {
  const pathname = usePathname();
  const { state, logout } = useAuth();
  const user = state.status === 'authenticated' ? state.user : null;

  if (!user) return null;

  return (
    <aside className={`sidebar${open ? ' open' : ''}`} aria-label="Primary">
      <div className="sidebar-brand">
        <Icon name="cloud" size={26} />
        <span>Personal Cloud</span>
      </div>

      <nav className="sidebar-nav">
        {NAV.filter((item) => !item.adminOnly || user.role === 'admin').map((item) => {
          const active = item.href === '/' ? pathname === '/' : pathname === item.href || pathname.startsWith(`${item.href}/`);
          return (
            <Link
              key={item.href}
              href={item.href}
              className={`nav-link${active ? ' active' : ''}`}
              aria-current={active ? 'page' : undefined}
              onClick={onNavigate}
            >
              <Icon name={item.icon} />
              {item.label}
            </Link>
          );
        })}
      </nav>

      <div className="sidebar-storage">
        <StorageMeter compact />
      </div>

      <div className="sidebar-user">
        <div className="sidebar-user-text">
          <strong title={user.display_name}>{user.display_name}</strong>
          <span title={user.email}>{user.email}</span>
        </div>
        <button type="button" className="icon-btn" onClick={() => void logout()} aria-label="Sign out" title="Sign out">
          <Icon name="logout" />
        </button>
      </div>
    </aside>
  );
}
