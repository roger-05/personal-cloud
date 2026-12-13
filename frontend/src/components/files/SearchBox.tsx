'use client';

import { useRouter } from 'next/navigation';
import { useState, type FormEvent } from 'react';
import { Icon } from '@/components/Icon';

export function SearchBox({ folderId }: { folderId: string | null }) {
  const router = useRouter();
  const [q, setQ] = useState('');

  function submit(e: FormEvent) {
    e.preventDefault();
    const params = new URLSearchParams();
    if (q.trim()) params.set('q', q.trim());
    if (folderId) params.set('folder_id', folderId);
    router.push(`/search?${params.toString()}`);
  }

  return (
    <form className="searchbox" role="search" onSubmit={submit}>
      <Icon name="search" size={16} />
      <input
        type="search"
        value={q}
        onChange={(e) => setQ(e.target.value)}
        placeholder={folderId ? 'Search this folder' : 'Search all files'}
        aria-label={folderId ? 'Search this folder' : 'Search all files'}
        maxLength={255}
      />
    </form>
  );
}
