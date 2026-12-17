import type { SharedWithMe, Sharee } from './api';

/** How somebody's files were opened to me, in words. */
export function describeAccess(w: SharedWithMe): string {
  if (w.all && w.via.includes('key') && w.via.includes('share')) return 'All folders (shared with you, and via their key)';
  if (w.all && w.via.includes('key')) return 'All folders (via their sharing key)';
  if (w.all) return 'All folders';
  const n = w.folders.length;
  return n === 1 ? '1 folder' : `${n} folders`;
}

/** People still to choose from: everybody in the directory who does not already have this access. */
export function candidates<T extends { id: string }>(directory: T[], already: Array<Pick<Sharee, 'id'>>): T[] {
  const have = new Set(already.map((p) => p.id));
  return directory.filter((p) => !have.has(p.id));
}

/** Keys are shown in groups so they can be read aloud or compared; the value itself is never altered. */
export function maskKey(key: string): string {
  return key.length <= 8 ? '•'.repeat(key.length) : `${key.slice(0, 4)}${'•'.repeat(12)}`;
}
