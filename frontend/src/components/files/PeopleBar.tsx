'use client';

import Link from 'next/link';
import { useEffect, useState } from 'react';
import { api, type OwnerInfo } from '@/lib/api';

// Whose files to browse: yours first, then everyone else's.
export function PeopleBar({ currentOwnerId }: { currentOwnerId?: string }) {
  const [owners, setOwners] = useState<OwnerInfo[] | null>(null);

  useEffect(() => {
    let cancelled = false;
    api
      .library()
      .then((r) => {
        if (!cancelled) setOwners(r.owners);
      })
      .catch(() => {
        if (!cancelled) setOwners([]);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  if (!owners || owners.length < 2) return null;
  const me = owners.find((o) => o.is_you);
  const others = owners.filter((o) => !o.is_you);
  const active = (o: OwnerInfo) => (currentOwnerId ? currentOwnerId === o.id : !!o.is_you);

  return (
    <nav className="tabs" aria-label="Whose files">
      {me && (
        <Link href="/files" className={`tab${active(me) ? ' active' : ''}`} aria-current={active(me) ? 'page' : undefined}>
          My files
        </Link>
      )}
      {others.map((o) => (
        <Link
          key={o.id}
          href={`/files/owner/${o.id}`}
          className={`tab${active(o) ? ' active' : ''}`}
          aria-current={active(o) ? 'page' : undefined}
        >
          {o.display_name}
        </Link>
      ))}
    </nav>
  );
}
