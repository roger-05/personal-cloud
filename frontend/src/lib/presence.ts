import type { Connection } from './api';

export function connectionLabel(c: Connection, now: Date = new Date()): string {
  if (c.status === 'connected') return 'Connected';
  if (!c.last_seen_at) return 'Disconnected';
  return `Disconnected · last seen ${relativeAgo(c.last_seen_at, now)}`;
}

export function connectionDetail(c: Connection): string {
  if (c.status !== 'connected') return '';
  const parts: string[] = [];
  if (c.active_sessions > 0) parts.push(c.active_sessions === 1 ? 'web' : `${c.active_sessions} browsers`);
  if (c.active_devices > 0) parts.push(c.active_devices === 1 ? 'desktop device' : `${c.active_devices} desktop devices`);
  return parts.join(' + ');
}

export function usagePercent(usedBytes: number, limitBytes: number): number {
  if (!(limitBytes > 0) || !(usedBytes > 0)) return 0;
  return Math.min(100, Math.round((usedBytes / limitBytes) * 100));
}

function relativeAgo(iso: string, now: Date): string {
  const secs = Math.max(0, Math.round((now.getTime() - new Date(iso).getTime()) / 1000));
  if (secs < 60) return 'just now';
  const mins = Math.floor(secs / 60);
  if (mins < 60) return `${mins} min ago`;
  const hours = Math.floor(mins / 60);
  if (hours < 48) return `${hours} h ago`;
  return `${Math.floor(hours / 24)} days ago`;
}
