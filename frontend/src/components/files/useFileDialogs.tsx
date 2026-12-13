'use client';

import { useState, type ReactNode } from 'react';
import type { FileItem, SearchItem } from '@/lib/api';
import { PreviewModal } from './PreviewModal';
import { ShareDialog } from './ShareDialog';
import { VersionHistoryDialog } from './VersionHistoryDialog';

type Open = { kind: 'preview' | 'share' | 'versions'; file: FileItem } | null;

/** Search and recent results carry no checksum; the dialogs never need it. */
export function toFileItem(i: SearchItem): FileItem {
  return {
    id: i.id,
    folder_id: i.parent_id,
    name: i.name,
    mime_type: i.mime_type,
    size_bytes: i.size_bytes,
    sha256: '',
    created_at: i.created_at,
    updated_at: i.updated_at,
  };
}

export function useFileDialogs(onChanged?: () => void): { open: (kind: 'preview' | 'share' | 'versions', file: FileItem) => void; node: ReactNode } {
  const [state, setState] = useState<Open>(null);
  const close = () => setState(null);
  const node = state && (
    <>
      {state.kind === 'preview' && (
        <PreviewModal
          file={state.file}
          onClose={close}
          onShare={(file) => setState({ kind: 'share', file })}
          onVersions={(file) => setState({ kind: 'versions', file })}
        />
      )}
      {state.kind === 'share' && (
        <ShareDialog
          fileId={state.file.id}
          fileName={state.file.name}
          onClose={() => {
            close();
            onChanged?.();
          }}
        />
      )}
      {state.kind === 'versions' && (
        <VersionHistoryDialog file={state.file} onClose={close} onChanged={() => onChanged?.()} />
      )}
    </>
  );
  return { open: (kind, file) => setState({ kind, file }), node };
}
