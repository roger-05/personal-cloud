import { ApiError, request, type ErrorEnvelope, type FileItem, type FileVersion, type ParentId, type UploadSession } from './api';
import { backoffMs, chunkSizeFor, MAX_ATTEMPTS, nextRange, offsetFromDetails, shouldChunk, shouldRetry } from './chunking';

export interface TransferOptions {
  onProgress?: (loaded: number, total: number) => void;
  signal?: AbortSignal;
}

export interface UploadOptions extends TransferOptions {
  /** Top level of someone else's space (administrators only; the server refuses it for anyone else). */
  ownerId?: string;
}

const cancelled = () => new DOMException('Upload cancelled', 'AbortError');

function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(cancelled());
    const t = setTimeout(resolve, ms);
    signal?.addEventListener(
      'abort',
      () => {
        clearTimeout(t);
        reject(cancelled());
      },
      { once: true },
    );
  });
}

/** One request with upload progress, cancellation and the API's error envelope. Resolves with the parsed JSON body. */
function send<T>(
  method: 'POST' | 'PATCH',
  url: string,
  body: XMLHttpRequestBodyInit,
  o: TransferOptions & { contentType?: string; networkMessage: string },
): Promise<T> {
  return new Promise((resolve, reject) => {
    if (o.signal?.aborted) return reject(cancelled());
    const xhr = new XMLHttpRequest();
    xhr.open(method, url);
    xhr.withCredentials = true;
    xhr.responseType = 'text';
    if (o.contentType) xhr.setRequestHeader('Content-Type', o.contentType);
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) o.onProgress?.(e.loaded, e.total);
    };
    xhr.onload = () => {
      let data: unknown = null;
      try {
        data = xhr.responseText ? JSON.parse(xhr.responseText) : null;
      } catch {
        // A non-JSON body is reported through the status below.
      }
      if (xhr.status >= 200 && xhr.status < 300 && data) return resolve(data as T);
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
    xhr.onerror = () => reject(new ApiError(0, 'network_error', o.networkMessage));
    xhr.onabort = () => reject(cancelled());
    o.signal?.addEventListener('abort', () => xhr.abort(), { once: true });
    xhr.send(body);
  });
}

function sendForm<T>(url: string, file: File, opts: TransferOptions): Promise<T> {
  const form = new FormData();
  form.append('file', file, file.name);
  return send<T>('POST', url, form, {
    ...opts,
    networkMessage: 'The upload was interrupted. If your storage is nearly full, free some space and try again.',
  });
}

const resumeTarget = (id: string, start: number) => `/api/v1/uploads/${encodeURIComponent(id)}?offset=${start}`;

/** Resumable chunked upload, for large files. `target` is a new file in a folder, or a new version of a file. */
async function uploadChunked(
  file: File,
  target: { parentId: ParentId; ownerId?: string } | { fileId: string },
  opts: TransferOptions,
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
        const r = await send<{ upload: UploadSession }>('PATCH', resumeTarget(upload.id, range.start), file.slice(range.start, range.end), {
          signal: opts.signal,
          contentType: 'application/octet-stream',
          networkMessage: 'The connection was interrupted.',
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
          // Best effort: if the server cannot say where it is, retry from the offset we have.
        }
      }
    }
    for (;;) {
      const done = await request<{ upload: UploadSession; file?: FileItem }>('POST', `/uploads/${id}/complete`, {});
      if (done.file) {
        opts.onProgress?.(total, total);
        return done.file;
      }
      if (done.upload.status === 'failed') {
        throw new ApiError(422, done.upload.error ?? 'upload_failed', 'The server could not finish the upload.');
      }
      await sleep(1500, opts.signal);
    }
  } catch (e) {
    // Free the server-side slot and the partial data for anything that is not going to be resumed.
    void request('DELETE', `/uploads/${id}`).catch(() => undefined);
    throw e;
  }
}

/** Uploads a file into a folder (or the top level of `ownerId`'s space), in chunks when it is large. */
export async function uploadAuto(file: File, parentId: ParentId, opts: UploadOptions = {}): Promise<FileItem> {
  const single = async () => {
    const params = new URLSearchParams({ conflict: 'rename' });
    if (parentId) params.set('parent_id', parentId);
    else if (opts.ownerId) params.set('owner_id', opts.ownerId);
    return (await sendForm<{ file: FileItem }>(`/api/v1/files?${params.toString()}`, file, opts)).file;
  };
  if (!shouldChunk(file.size)) return single();
  try {
    return await uploadChunked(file, { parentId, ownerId: opts.ownerId }, opts);
  } catch (e) {
    // A proxy that blocks PATCH (or an older server) answers 404/405: fall back to one request.
    if (e instanceof ApiError && (e.status === 404 || e.status === 405) && e.code !== 'upload_not_found') return single();
    throw e;
  }
}

/** Uploads a new version of an existing file, in chunks when it is large. */
export async function uploadVersionAuto(
  fileId: string,
  file: File,
  opts: TransferOptions = {},
): Promise<{ file: FileItem; version?: FileVersion }> {
  if (!shouldChunk(file.size)) {
    return sendForm(`/api/v1/files/${encodeURIComponent(fileId)}/versions`, file, opts);
  }
  return { file: await uploadChunked(file, { fileId }, opts) };
}
