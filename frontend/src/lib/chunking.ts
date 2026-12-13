
export const CHUNKED_THRESHOLD = 1 * 1024 * 1024;

export const DEFAULT_CHUNK = 4 * 1024 * 1024;

/** How many times one chunk is retried before the upload is given up. */
export const MAX_ATTEMPTS = 8;

export function shouldChunk(size: number): boolean {
  return size >= CHUNKED_THRESHOLD;
}

export function chunkSizeFor(serverMax: number | undefined): number {
  if (!serverMax || !Number.isFinite(serverMax) || serverMax < 64 * 1024) return DEFAULT_CHUNK;
  return Math.min(DEFAULT_CHUNK, serverMax);
}

export function nextRange(offset: number, size: number, chunk: number): { start: number; end: number } | null {
  if (!Number.isInteger(offset) || offset < 0 || offset >= size || chunk <= 0) return null;
  return { start: offset, end: Math.min(offset + chunk, size) };
}

export function backoffMs(attempt: number): number {
  return Math.min(15_000, 500 * 2 ** Math.max(0, attempt - 1));
}

// Whether a failed chunk request is worth retrying.
export function shouldRetry(status: number): boolean {
  return status === 0 || status === 408 || status === 429 || status >= 500;
}

export function offsetFromDetails(details: Record<string, string> | undefined): number | null {
  const n = Number(details?.offset);
  return Number.isInteger(n) && n >= 0 ? n : null;
}
