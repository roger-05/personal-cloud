import type { AuditEntry } from './api';

const TEXT: Record<string, (e: AuditEntry) => string> = {
  'auth.login': (e) =>
    e.success
      ? `${e.actor_label} signed in`
      : `Failed sign-in for ${e.actor_label || 'an unknown address'}${reason(e)}`,
  'auth.logout': (e) => `${e.actor_label || 'Someone'} signed out`,
  'auth.password_changed': (e) => (e.success ? `${e.actor_label} changed their password` : `Password change refused for ${e.actor_label}${reason(e)}`),
  'auth.reset_requested': (e) => `${e.actor_label} asked for a password reset`,
  'auth.password_reset': (e) => (e.success ? `${e.actor_label} set a new password with a temporary one` : `Password reset refused for ${e.actor_label}${reason(e)}`),
  'admin.temp_password': (e) => `${e.actor_label} generated a temporary password for ${String(e.detail.email ?? 'a user')}`,
  'admin.reset_dismissed': (e) => `${e.actor_label} dismissed a password request`,
  'auth.register': (e) => (e.success ? `${e.actor_label} registered` : `Registration refused for ${e.actor_label}${reason(e)}`),
  'security.rate_limited': (e) => `Too many requests from ${e.ip}${e.detail.path ? ` (${String(e.detail.path)})` : ''} were refused`,
  'security.origin_blocked': (e) => `A request from another website (${String(e.detail.origin ?? 'unknown origin')}) was blocked`,
  'admin.user_disabled': (e) => `${e.actor_label} disabled ${String(e.detail.email ?? 'an account')}`,
  'admin.user_enabled': (e) => `${e.actor_label} re-enabled ${String(e.detail.email ?? 'an account')}`,
  'admin.sessions_revoked': (e) => `${e.actor_label} signed ${String(e.detail.email ?? 'a user')} out of ${String(e.detail.sessions ?? 'all')} browser(s)`,
  'admin.device_revoked': (e) => `${e.actor_label} revoked a desktop device`,
  'admin.quota_changed': (e) => `${e.actor_label} set the storage limit of ${String(e.detail.email ?? 'a user')} to ${String(e.detail.quota_bytes)}`,
  'admin.share_granted': (e) => `${e.actor_label} opened ${e.detail.scope === 'folder' ? 'a folder' : 'all folders'} of one user to another`,
  'admin.share_revoked': (e) => `${e.actor_label} revoked ${e.detail.via === 'key' ? 'access gained through a sharing key' : 'a sharing grant'} between two users`,
  'admin.key_regenerated': (e) => `${e.actor_label} regenerated a user’s sharing key, ending the old one`,
  'share.key_generated': (e) => `${e.actor_label || 'A user'} generated a new sharing key`,
  'system.backup': () => 'A backup was made',
  'system.restore': () => 'A backup was restored',
};

function reason(e: AuditEntry): string {
  const r = e.detail.reason;
  return typeof r === 'string' && r ? ` (${r.replace(/_/g, ' ')})` : '';
}

export function describeAudit(e: AuditEntry): string {
  return (TEXT[e.event] ?? (() => e.event))(e);
}

export const AUDIT_FILTERS: { value: string; label: string }[] = [
  { value: '', label: 'Everything' },
  { value: 'auth.', label: 'Sign-ins and sign-outs' },
  { value: 'security.', label: 'Blocked and throttled requests' },
  { value: 'admin.', label: 'Administrative actions' },
];
