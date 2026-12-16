import { ApiError } from '@/lib/api';

export function errorText(e: unknown, fallback: string) {
  return e instanceof ApiError ? e.message : fallback;
}
