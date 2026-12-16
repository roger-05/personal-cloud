'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import { ApiError, type FileItem, type ParentId } from './api';
import { uploadAuto } from './transfer';
import { formatBytes } from './format';

export type UploadStatus = 'queued' | 'uploading' | 'done' | 'error' | 'cancelled';

export interface UploadJob {
  id: number;
  name: string;
  size: number;
  loaded: number;
  status: UploadStatus;
  parentId: ParentId;
  /** Whose top level this goes into when parentId is null and it is not the signed-in user's (administrators). */
  ownerId?: string;
  error?: string;
  result?: FileItem;
}

const CONCURRENCY = 3;

// Upload queue: runs a few uploads at a time, reports per-file progress, and supports cancelling.
export function useUploads(opts: {
  /** Bytes currently free, used to reject files that cannot fit before sending them. */
  availableBytes: () => number | null;
  onJobFinished: (job: UploadJob) => void;
}) {
  const [jobs, setJobs] = useState<UploadJob[]>([]);
  const files = useRef(new Map<number, File>());
  const aborts = useRef(new Map<number, AbortController>());
  const nextId = useRef(1);
  const jobsRef = useRef<UploadJob[]>([]);
  const optsRef = useRef(opts);
  optsRef.current = opts;

  const commit = useCallback((next: UploadJob[]) => {
    jobsRef.current = next;
    setJobs(next);
  }, []);

  const patch = useCallback(
    (id: number, change: Partial<UploadJob>) => {
      commit(jobsRef.current.map((j) => (j.id === id ? { ...j, ...change } : j)));
    },
    [commit],
  );

  const pump = useCallback(() => {
    const running = jobsRef.current.filter((j) => j.status === 'uploading').length;
    const free = CONCURRENCY - running;
    const toStart = jobsRef.current.filter((j) => j.status === 'queued').slice(0, Math.max(0, free));
    for (const job of toStart) {
      const file = files.current.get(job.id);
      if (!file) continue;
      const controller = new AbortController();
      aborts.current.set(job.id, controller);
      patch(job.id, { status: 'uploading' });
      uploadAuto(file, job.parentId, {
        ownerId: job.ownerId,
        signal: controller.signal,
        onProgress: (loaded) => patch(job.id, { loaded }),
      })
        .then((result) => {
          patch(job.id, { status: 'done', loaded: job.size, result });
        })
        .catch((e: unknown) => {
          if (e instanceof DOMException && e.name === 'AbortError') {
            patch(job.id, { status: 'cancelled' });
          } else {
            patch(job.id, {
              status: 'error',
              error: e instanceof ApiError ? e.message : 'Upload failed. Please try again.',
            });
          }
        })
        .finally(() => {
          files.current.delete(job.id);
          aborts.current.delete(job.id);
          const finished = jobsRef.current.find((j) => j.id === job.id);
          if (finished) optsRef.current.onJobFinished(finished);
          pump();
        });
    }
  }, [patch]);

  const enqueue = useCallback(
    (list: File[], parentId: ParentId, ownerId?: string) => {
      if (list.length === 0) return;
      let available = optsRef.current.availableBytes();
      // Bytes already promised to queued/uploading jobs are not free any more.
      if (available !== null) {
        for (const j of jobsRef.current) {
          if (j.status === 'queued' || j.status === 'uploading') available -= j.size - j.loaded;
        }
      }
      const added: UploadJob[] = list.map((file) => {
        const id = nextId.current++;
        const job: UploadJob = { id, name: file.name, size: file.size, loaded: 0, status: 'queued', parentId, ownerId };
        if (available !== null && file.size > available) {
          // Refuse up front: sending gigabytes only to be rejected wastes time.
          return {
            ...job,
            status: 'error',
            error: `Not enough storage space: needs ${formatBytes(file.size)}, ${formatBytes(Math.max(0, available))} free.`,
          };
        }
        if (available !== null) available -= file.size;
        files.current.set(id, file);
        return job;
      });
      commit([...jobsRef.current, ...added]);
      pump();
    },
    [commit, pump],
  );

  const cancel = useCallback(
    (id: number) => {
      const controller = aborts.current.get(id);
      if (controller) {
        controller.abort();
        return;
      }
      files.current.delete(id);
      patch(id, { status: 'cancelled' });
    },
    [patch],
  );

  const clearFinished = useCallback(() => {
    commit(jobsRef.current.filter((j) => j.status === 'queued' || j.status === 'uploading'));
  }, [commit]);

  // Warn before leaving the page while uploads are running.
  const active = jobs.some((j) => j.status === 'queued' || j.status === 'uploading');
  useEffect(() => {
    if (!active) return;
    const handler = (e: BeforeUnloadEvent) => {
      e.preventDefault();
    };
    window.addEventListener('beforeunload', handler);
    return () => window.removeEventListener('beforeunload', handler);
  }, [active]);

  return { jobs, enqueue, cancel, clearFinished, active };
}
