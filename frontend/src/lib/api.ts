import { backoffMs, chunkSizeFor, MAX_ATTEMPTS, nextRange, offsetFromDetails, shouldRetry, shouldChunk } from './chunking';

export type Role = 'user' | 'admin';

export interface User {
  id: string;
  email: string;
  display_name: string;
  role: Role;
  is_active: boolean;
  created_at: string;
}

export interface MyDevice {
  id: string;
  name: string;
  platform: string;
  client_version: string;
  created_at: string;
  last_seen_at: string | null;
  revoked_at: string | null;
}

export interface FolderItem {
  id: string;
  parent_id: string | null;
  name: string;
  created_at: string;
  updated_at: string;
}

export interface FileItem {
  id: string;
  folder_id: string | null;
  name: string;
  mime_type: string;
  size_bytes: number;
  sha256: string;
  created_at: string;
  updated_at: string;
}

export interface Crumb {
  id: string;
  name: string;
}

export interface OwnerInfo {
  id: string;
  display_name: string;
  is_you?: boolean;
}

export interface Permissions {
  can_modify: boolean; // rename, move, delete, upload, new versions
  can_upload: boolean;
}

export interface FolderContents {
  folder: FolderItem | null; // null = top level
  breadcrumbs: Crumb[];
  folders: FolderItem[];
  files: FileItem[];
  owner: OwnerInfo;
  permissions: Permissions;
}

export type Category =
  | 'image' | 'video' | 'audio' | 'pdf' | 'document' | 'spreadsheet' | 'presentation' | 'archive' | 'text' | 'other' | 'folder';

export interface FileVersion {
  version: number;
  size_bytes: number;
  mime_type: string;
  sha256: string;
  created_at: string;
  restored_from: number | null;
  is_current: boolean;
}

export interface SearchItem {
  kind: 'file' | 'folder';
  id: string;
  parent_id: string | null;
  name: string;
  mime_type: string;
  size_bytes: number;
  category: Category;
  path: string;
  created_at: string;
  updated_at: string;
}

export interface SearchResult {
  items: SearchItem[];
  total: number;
  limit: number;
  offset: number;
}

export interface SearchParams {
  q?: string;
  type?: string;
  ext?: string;
  folder_id?: string; // folder id or "root"
  recursive?: boolean;
  modified_after?: string; // YYYY-MM-DD
  modified_before?: string;
  sort?: 'name' | 'size' | 'modified';
  order?: 'asc' | 'desc';
  limit?: number;
  offset?: number;
}

export interface TrashEntry {
  kind: 'file' | 'folder';
  id: string;
  name: string;
  mime_type?: string;
  size_bytes: number;
  file_count: number;
  deleted_at: string;
  original_path: string;
  purge_at: string | null;
}

export interface Restored {
  kind: 'file' | 'folder';
  id: string;
  name: string;
  parent_id: string | null;
  relocated: boolean;
  renamed: boolean;
}

export type ShareStatus = 'active' | 'expired' | 'revoked' | 'file_in_trash';

export interface Share {
  id: string;
  file_id: string;
  file_name: string;
  file_size_bytes: number;
  mime_type: string;
  url: string;
  has_password: boolean;
  allow_download: boolean;
  expires_at: string | null;
  revoked_at: string | null;
  created_at: string;
  updated_at: string;
  access_count: number;
  download_count: number;
  last_accessed_at: string | null;
  status: ShareStatus;
}

export interface Preview {
  kind: 'image' | 'pdf' | 'audio' | 'video' | 'text' | 'document' | 'none';
  supported: boolean;
  reason?: 'unsupported_type' | 'binary' | 'too_large' | 'unreadable';
  mime_type: string;
  text?: string;
  truncated?: boolean;
}

export interface ActivityEntry {
  id: number;
  event: string;
  file_id: string | null;
  folder_id: string | null;
  share_id: string | null;
  item_name: string;
  detail: Record<string, unknown>;
  created_at: string;
  actor_id?: string | null;
  actor_name?: string | null;
  admin_action?: boolean;
}

export type ConnectionStatus = 'connected' | 'disconnected';

export interface Connection {
  status: ConnectionStatus;
  last_seen_at: string | null;
  active_sessions: number; // web sessions with a recent heartbeat
  open_sessions: number; // unexpired web sessions
  active_devices: number; // desktop devices with an open sync connection now
  devices: number; // registered desktop devices
}

export interface AdminUser extends User {
  connection: Connection;
  storage: StorageUsage;
  last_activity_at: string | null;
}

export interface AdminSession {
  id: string;
  created_at: string;
  last_seen_at: string;
  expires_at: string;
  user_agent: string;
  ip_address: string;
  active: boolean;
}

export interface AdminDevice {
  id: string;
  name: string;
  platform: string;
  client_version: string;
  created_at: string;
  last_seen_at: string | null;
  active: boolean;
}

export interface AdminActivityEntry extends ActivityEntry {
  owner_id: string;
  owner_name: string;
}

export interface PublicShare {
  requires_password: boolean;
  unlocked: boolean;
  file?: { name: string; size_bytes: number; mime_type: string; category: Category };
  allow_download?: boolean;
  expires_at?: string | null;
}

export interface StorageUsage {
  used_bytes: number;
  limit_bytes: number;
  file_count: number;
  folder_count: number;
}

export interface Readiness {
  status: string;
  version: string;
  database?: string;
}

export interface UploadSession {
  id: string;
  kind: 'file' | 'version';
  status: 'active' | 'completing' | 'completed' | 'aborted' | 'failed';
  name?: string;
  size: number;
  offset: number;
  result_file_id?: string;
  error?: string;
  max_chunk_bytes: number;
}

export interface AuditEntry {
  id: number;
  at: string;
  event: string;
  success: boolean;
  actor_id: string | null;
  actor_label: string;
  target_user_id: string | null;
  ip: string;
  detail: Record<string, unknown>;
}

export interface HealthAlert {
  level: 'warning' | 'critical';
  code: string;
  message: string;
}

export interface StorageObjectStats {
  logical_bytes: number;
  physical_bytes: number;
  stored_bytes: number;
  saved_bytes: number;
  objects: number;
  references: number;
  shared_objects: number;
  encrypted_objects: number;
  plaintext_objects: number;
  garbage_objects: number;
}

export interface AdminHealth {
  server: { version: string; started_at: string; uptime_seconds: number; go_version: string; goroutines: number; memory_alloc_bytes: number };
  database: { ok: boolean; latency_ms: number; schema_version?: number | null; size_bytes?: number; connections: { open: number; idle: number; max: number } };
  storage: {
    disk_free_bytes?: number;
    disk_total_bytes?: number;
    disk_free_percent?: number;
    pending_deletions: number;
    users_used_bytes: number;
    objects?: StorageObjectStats;
    top_users?: { id: string; display_name: string; used_bytes: number; limit_bytes: number }[];
  };
  uploads?: { active: number; completing: number; received_bytes: number; declared_bytes: number };
  users: { total: number; active: number; admins: number; online: number };
  devices: { registered: number; connected: number };
  security: {
    features: {
      encryption_at_rest: boolean;
      encryption_key_id?: string;
      deduplication: boolean;
      rate_limiting: boolean;
      hsts: boolean;
      session_idle_ttl_seconds: number;
      secure_cookies: boolean;
      https_origin: boolean;
    };
    last_24h?: { failed_logins_24h: number; logins_24h: number; rate_limited_24h: number; admin_actions_24h: number };
  };
  maintenance: { last_run_at: string | null };
  alerts: HealthAlert[];
  checked_at: string;
}

export interface AdminDeviceRow {
  id: string;
  name: string;
  platform: string;
  client_version: string;
  active: boolean;
  last_seen_at: string | null;
  owner_id: string;
  owner_email: string;
  owner_name: string;
}

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly details: Record<string, string>;

  constructor(status: number, code: string, message: string, details: Record<string, string> = {}) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

interface ErrorEnvelope {
  error?: { code?: string; message?: string; details?: Record<string, string> };
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  let res: Response;
  try {
    res = await fetch(`/api/v1${path}`, {
      method,
      credentials: 'same-origin',
      cache: 'no-store',
      headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch {
    throw new ApiError(0, 'network_error', 'Cannot reach the server. Check your connection and try again.');
  }

  if (res.status === 204) {
    return undefined as T;
  }

  const text = await res.text();
  let data: unknown = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
  }

  if (!res.ok) {
    const env = (data ?? {}) as ErrorEnvelope;
    throw new ApiError(
      res.status,
      env.error?.code ?? 'unknown_error',
      env.error?.message ??
        (res.status >= 500 ? 'The server is unavailable. Please try again shortly.' : `Request failed (${res.status})`),
      env.error?.details ?? {},
    );
  }
  return data as T;
}

export type ParentId = string | null;

export const downloadUrl = (fileId: string) => `/api/v1/files/${encodeURIComponent(fileId)}/content`;
export const inlineUrl = (fileId: string) => `/api/v1/files/${encodeURIComponent(fileId)}/inline`;
export const versionDownloadUrl = (fileId: string, version: number) =>
  `/api/v1/files/${encodeURIComponent(fileId)}/versions/${version}/content`;
export const publicBase = (token: string) => `/api/v1/public/shares/${encodeURIComponent(token)}`;

// Uploads one file with progress reporting.
export function uploadFile(
  file: File,
  parentId: ParentId,
  opts: {
    onProgress?: (loaded: number, total: number) => void;
    signal?: AbortSignal;
    /** Top level of someone else's space (administrators only; the server refuses it for anyone else). */
    ownerId?: string;
  } = {},
): Promise<FileItem> {
  const params = new URLSearchParams({ conflict: 'rename' });
  if (parentId) params.set('parent_id', parentId);
  else if (opts.ownerId) params.set('owner_id', opts.ownerId);
  return xhrUpload<{ file: FileItem }>(`/api/v1/files?${params.toString()}`, file, opts).then((d) => d.file);
}

export function uploadVersion(
  fileId: string,
  file: File,
  opts: { onProgress?: (loaded: number, total: number) => void; signal?: AbortSignal } = {},
): Promise<{ file: FileItem; version: FileVersion }> {
  return xhrUpload(`/api/v1/files/${encodeURIComponent(fileId)}/versions`, file, opts);
}

function xhrUpload<T>(
  url: string,
  file: File,
  opts: { onProgress?: (loaded: number, total: number) => void; signal?: AbortSignal },
): Promise<T> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open('POST', url);
    xhr.withCredentials = true;
    xhr.responseType = 'text';

    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) opts.onProgress?.(e.loaded, e.total);
    };
    xhr.onload = () => {
      let data: unknown = null;
      try {
        data = xhr.responseText ? JSON.parse(xhr.responseText) : null;
      } catch {
      }
      if (xhr.status >= 200 && xhr.status < 300 && data) {
        resolve(data as T);
        return;
      }
      const env = (data ?? {}) as ErrorEnvelope;
      reject(
        new ApiError(
          xhr.status,
          env.error?.code ?? 'unknown_error',
          env.error?.message ?? `Upload failed (${xhr.status})`,
          env.error?.details ?? {},
        ),
      );
    };
    xhr.onerror = () =>
      reject(
        new ApiError(
          0,
          'network_error',
          'The upload was interrupted. If your storage is nearly full, free some space and try again.',
        ),
      );
    xhr.onabort = () => reject(new DOMException('Upload cancelled', 'AbortError'));
    if (opts.signal) {
      if (opts.signal.aborted) {
        reject(new DOMException('Upload cancelled', 'AbortError'));
        return;
      }
      opts.signal.addEventListener('abort', () => xhr.abort(), { once: true });
    }

    const form = new FormData();
    form.append('file', file, file.name);
    xhr.send(form);
  });
}

function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(new DOMException('Upload cancelled', 'AbortError'));
    const t = setTimeout(resolve, ms);
    signal?.addEventListener(
      'abort',
      () => {
        clearTimeout(t);
        reject(new DOMException('Upload cancelled', 'AbortError'));
      },
      { once: true },
    );
  });
}

function xhrChunk(
  uploadId: string,
  start: number,
  blob: Blob,
  opts: { onProgress?: (loaded: number) => void; signal?: AbortSignal },
): Promise<{ upload: UploadSession }> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open('PATCH', `/api/v1/uploads/${encodeURIComponent(uploadId)}?offset=${start}`);
    xhr.withCredentials = true;
    xhr.responseType = 'text';
    xhr.setRequestHeader('Content-Type', 'application/octet-stream');
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) opts.onProgress?.(e.loaded);
    };
    xhr.onload = () => {
      let data: unknown = null;
      try {
        data = xhr.responseText ? JSON.parse(xhr.responseText) : null;
      } catch {
      }
      if (xhr.status >= 200 && xhr.status < 300 && data) return resolve(data as { upload: UploadSession });
      const env = (data ?? {}) as ErrorEnvelope;
      reject(
        new ApiError(
          xhr.status,
          env.error?.code ?? 'unknown_error',
          env.error?.message ?? `Upload failed (${xhr.status})`,
          env.error?.details ?? {},
        ),
      );
    };
    xhr.onerror = () => reject(new ApiError(0, 'network_error', 'The connection was interrupted.'));
    xhr.onabort = () => reject(new DOMException('Upload cancelled', 'AbortError'));
    if (opts.signal) {
      if (opts.signal.aborted) return reject(new DOMException('Upload cancelled', 'AbortError'));
      opts.signal.addEventListener('abort', () => xhr.abort(), { once: true });
    }
    xhr.send(blob);
  });
}

// Resumable upload for large files.
export async function uploadLarge(
  file: File,
  target: { parentId: ParentId; ownerId?: string } | { fileId: string },
  opts: { onProgress?: (loaded: number, total: number) => void; signal?: AbortSignal } = {},
): Promise<FileItem> {
  const body: Record<string, unknown> = { size: file.size, name: file.name, conflict: 'rename' };
  if ('fileId' in target) body.file_id = target.fileId;
  else if (target.parentId) body.parent_id = target.parentId;
  else if (target.ownerId) body.owner_id = target.ownerId;
  const { upload } = await request<{ upload: UploadSession }>('POST', '/uploads', body);
  const id = encodeURIComponent(upload.id);
  const total = file.size;
  try {
    const chunk = chunkSizeFor(upload.max_chunk_bytes);
    let offset = upload.offset;
    let attempt = 0;
    for (let range = nextRange(offset, total, chunk); range; range = nextRange(offset, total, chunk)) {
      try {
        const r = await xhrChunk(upload.id, range.start, file.slice(range.start, range.end), {
          signal: opts.signal,
          onProgress: (loaded) => opts.onProgress?.(range.start + loaded, total),
        });
        offset = r.upload.offset;
        attempt = 0;
        opts.onProgress?.(offset, total);
      } catch (e) {
        if (e instanceof DOMException) throw e; // cancelled
        if (e instanceof ApiError && e.code === 'offset_mismatch') {
          const at = offsetFromDetails(e.details);
          if (at === null) throw e;
          offset = at;
          continue;
        }
        const status = e instanceof ApiError ? e.status : 0;
        if (!shouldRetry(status) || ++attempt >= MAX_ATTEMPTS) throw e;
        await sleep(backoffMs(attempt), opts.signal);
        try {
          offset = (await request<{ upload: UploadSession }>('GET', `/uploads/${id}`)).upload.offset;
        } catch {
        }
      }
    }
    for (;;) {
      const done = await request<{ upload: UploadSession; file?: FileItem }>('POST', `/uploads/${id}/complete`, {});
      if (done.file) {
        opts.onProgress?.(total, total);
        return done.file;
      }
      if (done.upload.status === 'failed') throw new ApiError(422, done.upload.error ?? 'upload_failed', 'The server could not finish the upload.');
      await sleep(1500, opts.signal);
    }
  } catch (e) {
    // Free the server-side slot and the partial data for anything that is not going to be resumed.
    void request('DELETE', `/uploads/${id}`).catch(() => undefined);
    throw e;
  }
}

export async function uploadAuto(
  file: File,
  parentId: ParentId,
  opts: { onProgress?: (loaded: number, total: number) => void; signal?: AbortSignal; ownerId?: string } = {},
): Promise<FileItem> {
  if (!shouldChunk(file.size)) return uploadFile(file, parentId, opts);
  try {
    return await uploadLarge(file, { parentId, ownerId: opts.ownerId }, opts);
  } catch (e) {
    if (e instanceof ApiError && (e.status === 404 || e.status === 405) && e.code !== 'upload_not_found') return uploadFile(file, parentId, opts);
    throw e;
  }
}

export async function uploadVersionAuto(
  fileId: string,
  file: File,
  opts: { onProgress?: (loaded: number, total: number) => void; signal?: AbortSignal } = {},
): Promise<{ file: FileItem; version?: FileVersion }> {
  if (!shouldChunk(file.size)) return uploadVersion(fileId, file, opts);
  const f = await uploadLarge(file, { fileId }, opts);
  return { file: f };
}

export const api = {
  register: (input: { email: string; display_name: string; password: string }) =>
    request<{ user: User }>('POST', '/auth/register', input),
  login: (input: { email: string; password: string }) => request<{ user: User }>('POST', '/auth/login', input),
  setup: () => request<{ needs_setup: boolean; registration_open: boolean }>('GET', '/setup'),
  logout: () => request<void>('POST', '/auth/logout'),
  me: () => request<{ user: User }>('GET', '/auth/me'),
  updateMe: (display_name: string) => request<{ user: User }>('PATCH', '/auth/me', { display_name }),
  changePassword: (input: { current_password: string; new_password: string }) =>
    request<{ user: User; other_sessions_ended: number }>('POST', '/auth/change-password', input),
  myDevices: () => request<{ devices: MyDevice[] }>('GET', '/sync/devices'),
  revokeMyDevice: (id: string) => request<void>('DELETE', `/sync/devices/${encodeURIComponent(id)}`),
  listFolder: (id: string | null, ownerId?: string) =>
    request<FolderContents>(
      'GET',
      id ? `/folders/${encodeURIComponent(id)}` : `/folders/root${ownerId ? `?owner_id=${encodeURIComponent(ownerId)}` : ''}`,
    ),
  library: () => request<{ owners: OwnerInfo[] }>('GET', '/library'),
  createFolder: (name: string, parentId: ParentId, ownerId?: string) =>
    request<{ folder: FolderItem }>('POST', '/folders', {
      name,
      parent_id: parentId,
      ...(parentId === null && ownerId ? { owner_id: ownerId } : {}),
    }),
  renameFolder: (id: string, name: string) => request<{ folder: FolderItem }>('PATCH', `/folders/${id}`, { name }),
  moveFolder: (id: string, parentId: ParentId) =>
    request<{ folder: FolderItem }>('PATCH', `/folders/${id}`, { parent_id: parentId }),
  deleteFolder: (id: string) => request<void>('DELETE', `/folders/${id}`),
  renameFile: (id: string, name: string) => request<{ file: FileItem }>('PATCH', `/files/${id}`, { name }),
  moveFile: (id: string, parentId: ParentId) =>
    request<{ file: FileItem }>('PATCH', `/files/${id}`, { parent_id: parentId }),
  copyFile: (id: string, parentId: ParentId) =>
    request<{ file: FileItem }>('POST', `/files/${id}/copy`, { parent_id: parentId }),
  deleteFile: (id: string) => request<void>('DELETE', `/files/${id}`),
  usage: () => request<{ usage: StorageUsage }>('GET', '/storage/usage'),

  preview: (id: string) => request<{ file: FileItem; preview: Preview }>('GET', `/files/${id}/preview`),

  versions: (id: string) => request<{ versions: FileVersion[] }>('GET', `/files/${id}/versions`),
  restoreVersion: (id: string, version: number) =>
    request<{ file: FileItem; version: FileVersion }>('POST', `/files/${id}/versions/${version}/restore`),
  deleteVersion: (id: string, version: number) => request<void>('DELETE', `/files/${id}/versions/${version}`),

  search: (p: SearchParams) => {
    const qs = new URLSearchParams();
    for (const [k, v] of Object.entries(p)) if (v !== undefined && v !== '') qs.set(k, String(v));
    return request<SearchResult>('GET', `/search?${qs.toString()}`);
  },
  recent: (limit = 50) => request<{ items: SearchItem[] }>('GET', `/recent?limit=${limit}`),

  trash: () => request<{ entries: TrashEntry[] }>('GET', '/trash'),
  restoreTrash: (kind: 'file' | 'folder', id: string) =>
    request<{ restored: Restored }>('POST', `/trash/${kind}/${id}/restore`),
  purgeTrash: (kind: 'file' | 'folder', id: string) => request<void>('DELETE', `/trash/${kind}/${id}`),
  emptyTrash: () => request<{ deleted: number }>('DELETE', '/trash'),

  createShare: (
    fileId: string,
    input: { password?: string; allow_download?: boolean; expires_at?: string | null },
  ) => request<{ share: Share }>('POST', `/files/${fileId}/shares`, input),
  sharesForFile: (fileId: string) => request<{ shares: Share[] }>('GET', `/files/${fileId}/shares`),
  shares: () => request<{ shares: Share[] }>('GET', '/shares'),
  updateShare: (
    id: string,
    input: { password?: string | null; allow_download?: boolean; expires_at?: string | null },
  ) => request<{ share: Share }>('PATCH', `/shares/${id}`, input),
  revokeShare: (id: string) => request<void>('DELETE', `/shares/${id}`),

  activity: (p: { type?: string; file_id?: string; share_id?: string; before?: number; limit?: number } = {}) => {
    const qs = new URLSearchParams();
    for (const [k, v] of Object.entries(p)) if (v !== undefined && v !== '') qs.set(k, String(v));
    return request<{ entries: ActivityEntry[]; next_before: number }>('GET', `/activity?${qs.toString()}`);
  },

  // ---- administration (administrators only) ----
  adminUsers: () => request<{ users: AdminUser[] }>('GET', '/admin/users'),
  adminCreateUser: (input: { email: string; display_name: string; password: string }) =>
    request<{ user: User }>('POST', '/admin/users', input),
  adminHealth: () => request<AdminHealth>('GET', '/admin/health'),
  adminVerifyStorage: () =>
    request<{ ok: boolean; checked: number; problems: { physical_id: string; kind: string; detail?: string }[] }>('GET', '/admin/storage/verify'),
  adminAudit: (p: { event?: string; success?: boolean; before?: number; limit?: number } = {}) => {
    const q = new URLSearchParams();
    if (p.event) q.set('event', p.event);
    if (p.success !== undefined) q.set('success', String(p.success));
    if (p.before) q.set('before', String(p.before));
    if (p.limit) q.set('limit', String(p.limit));
    const qs = q.toString();
    return request<{ entries: AuditEntry[]; next: number }>('GET', `/admin/audit${qs ? `?${qs}` : ''}`);
  },
  adminSetUserActive: (id: string, isActive: boolean) =>
    request<{ user: AdminUser }>('PATCH', `/admin/users/${encodeURIComponent(id)}`, { is_active: isActive }),
  adminSetQuota: (id: string, bytes: number | null) =>
    request<{ user: AdminUser }>('PATCH', `/admin/users/${encodeURIComponent(id)}`, { quota_bytes: bytes }),
  adminRevokeSessions: (id: string) =>
    request<{ revoked_sessions: number }>('POST', `/admin/users/${encodeURIComponent(id)}/revoke-sessions`),
  adminDevices: () => request<{ devices: AdminDeviceRow[] }>('GET', '/admin/devices'),
  adminRevokeDevice: (id: string) => request<void>('DELETE', `/admin/devices/${encodeURIComponent(id)}`),
  adminUser: (id: string) =>
    request<{
      user: AdminUser;
      sessions: AdminSession[];
      devices: AdminDevice[];
      recent_activity: AdminActivityEntry[];
    }>('GET', `/admin/users/${encodeURIComponent(id)}`),
  adminActivity: (p: { admin_only?: boolean; user_id?: string; type?: string; before?: number; limit?: number } = {}) => {
    const qs = new URLSearchParams();
    for (const [k, v] of Object.entries(p)) if (v !== undefined && v !== '') qs.set(k, String(v));
    return request<{ entries: AdminActivityEntry[]; next_before: number }>('GET', `/admin/activity?${qs.toString()}`);
  },

  publicShare: (token: string) => request<PublicShare>('GET', `/public/shares/${encodeURIComponent(token)}`),
  unlockShare: (token: string, password: string) =>
    request<void>('POST', `/public/shares/${encodeURIComponent(token)}/unlock`, { password }),
  publicPreview: (token: string) =>
    request<{ preview: Preview }>('GET', `/public/shares/${encodeURIComponent(token)}/preview`),
  ready: () => request<Readiness>('GET', '/health/ready'),
};
