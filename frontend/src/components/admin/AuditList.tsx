'use client';

import { Icon } from '@/components/Icon';
import { type AdminActivityEntry } from '@/lib/api';
import { activityIcon, describeActivity, describeActor } from '@/lib/activity';
import { formatDateTime, formatRelative } from '@/lib/format';

export function AuditList({ entries, empty }: { entries: AdminActivityEntry[]; empty: string }) {
  if (entries.length === 0) return <p className="empty">{empty}</p>;
  return (
    <ul className="activity-list">
      {entries.map((e) => {
        const actor = describeActor(e);
        return (
          <li key={e.id}>
            <Icon name={activityIcon(e.event)} size={18} />
            <span>
              {describeActivity(e)}
              <span className="muted">
                {' '}
                · {e.owner_name}’s files{actor ? ` · ${actor}` : ''}
              </span>
            </span>
            <time className="muted" dateTime={e.created_at} title={formatDateTime(e.created_at)}>
              {formatRelative(e.created_at)}
            </time>
          </li>
        );
      })}
    </ul>
  );
}
