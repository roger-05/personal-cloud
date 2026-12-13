import type { IconName } from '@/components/Icon';
import type { ActivityEntry } from './api';

const q = (s: string) => `“${s}”`;
const str = (v: unknown): string => (typeof v === 'string' ? v : '');
const num = (v: unknown): number | null => (typeof v === 'number' ? v : null);

export function describeActivity(e: ActivityEntry): string {
  const n = q(e.item_name || 'an item');
  const d = e.detail ?? {};
  switch (e.event) {
    case 'file.uploaded': return `Uploaded ${n}`;
    case 'file.downloaded': return num(d.version) ? `Downloaded version ${num(d.version)} of ${n}` : `Downloaded ${n}`;
    case 'file.renamed': return str(d.from) ? `Renamed ${q(str(d.from))} to ${n}` : `Renamed ${n}`;
    case 'file.moved': return `Moved ${n}`;
    case 'file.copied': return str(d.source) ? `Copied ${q(str(d.source))} as ${n}` : `Copied ${n}`;
    case 'file.version_added': return `Uploaded version ${num(d.version) ?? ''} of ${n}`.replace('  ', ' ');
    case 'file.version_restored': return `Restored version ${num(d.restored_from) ?? '?'} of ${n} as version ${num(d.version) ?? '?'}`;
    case 'file.version_deleted': return `Deleted version ${num(d.version) ?? '?'} of ${n}`;
    case 'file.trashed': return `Moved ${n} to the trash`;
    case 'file.restored': return `Restored ${n} from the trash`;
    case 'file.deleted': return d.reason === 'trash_retention' ? `${n} was deleted automatically after its time in the trash` : `Permanently deleted ${n}`;
    case 'folder.created': return `Created folder ${n}`;
    case 'folder.renamed': return str(d.from) ? `Renamed folder ${q(str(d.from))} to ${n}` : `Renamed folder ${n}`;
    case 'folder.moved': return `Moved folder ${n}`;
    case 'folder.trashed': return `Moved folder ${n} to the trash`;
    case 'folder.restored': return `Restored folder ${n} from the trash`;
    case 'folder.deleted': return d.reason === 'trash_retention' ? `Folder ${n} was deleted automatically after its time in the trash` : `Permanently deleted folder ${n}`;
    case 'share.created': return `Created a share link for ${n}`;
    case 'share.updated': return `Changed the share link for ${n}`;
    case 'share.revoked': return `Revoked the share link for ${n}`;
    case 'share.opened': return `Someone opened the share link for ${n}`;
    case 'share.downloaded': return `Someone downloaded ${n} through its share link`;
    case 'admin.user_viewed': return `Viewed the account details of ${n}`;
    case 'share.unlock_failed': return d.locked ? `Wrong passwords were entered for ${n}; the link is temporarily locked` : `A wrong password was entered for the link to ${n}`;
    default: return `${e.event} ${n}`;
  }
}

// Who did it, when that was not the owner: "by Alice", or "by Alice (administrator)".
export function describeActor(e: ActivityEntry): string {
  if (!e.actor_id) return '';
  const who = e.actor_name || 'another user';
  return e.admin_action ? `by ${who} (administrator)` : `by ${who}`;
}

export function activityIcon(event: string): IconName {
  if (event.startsWith('admin.')) return 'shield';
  if (event.startsWith('share.')) return event === 'share.unlock_failed' ? 'alert' : 'link';
  if (event.includes('trashed') || event.includes('deleted')) return 'trash';
  if (event.includes('restored')) return 'restore';
  if (event.includes('version')) return 'history';
  if (event.includes('downloaded')) return 'download';
  if (event.includes('uploaded')) return 'upload';
  if (event.startsWith('folder.')) return 'folder';
  if (event.includes('moved')) return 'move';
  if (event.includes('copied')) return 'copy';
  if (event.includes('renamed')) return 'edit';
  return 'file';
}
