'use client';

import Link from 'next/link';
import { useEffect, useState } from 'react';
import { Icon } from '@/components/Icon';
import { errorText } from '@/components/files/Dialogs';
import { api, type SharedWithMe } from '@/lib/api';
import { describeAccess } from '@/lib/sharing';

export function WithMeTab() {
  const [owners, setOwners] = useState<SharedWithMe[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    api
      .sharedWithMe()
      .then((r) => setOwners(r.owners))
      .catch((e) => setError(errorText(e)));
  }, []);

  return (
    <section className="panel" aria-label="Shared with me">
      <h2>Shared with me</h2>
      <p className="muted">Folders other people opened to you. You can preview, download, and copy them to My files; only the owner can change them.</p>
      {error && (
        <p className="field-error" role="alert">
          {error}
        </p>
      )}
      {!owners && !error && <p className="muted">Loading…</p>}
      {owners?.length === 0 && <p className="empty">Nobody has shared anything with you.</p>}
      <ul className="share-list">
        {owners?.map((o) => (
          <li key={o.owner.id} className="share-card">
            <div className="share-top">
              <strong>{o.owner.display_name}</strong>
              <span className="muted">{describeAccess(o)}</span>
            </div>
            <ul className="share-list">
              {o.all && (
                <li className="share-row">
                  <Link href={`/files/owner/${o.owner.id}`} className="btn btn-quiet btn-with-icon">
                    <Icon name="folder" size={16} /> All of {o.owner.display_name}’s folders
                  </Link>
                </li>
              )}
              {o.folders.map((f) => (
                <li key={f.id} className="share-row">
                  <Link href={`/files/${f.id}`} className="btn btn-quiet btn-with-icon">
                    <Icon name="folder" size={16} /> {f.name}
                  </Link>
                </li>
              ))}
            </ul>
          </li>
        ))}
      </ul>
    </section>
  );
}
