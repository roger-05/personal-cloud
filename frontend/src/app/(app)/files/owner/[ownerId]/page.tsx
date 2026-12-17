'use client';

import { use } from 'react';
import { FileExplorer } from '@/components/files/FileExplorer';

/** The top level of another user's files: only reachable if they opened their whole space to you, and always read-only. */
export default function OwnerRootPage({ params }: { params: Promise<{ ownerId: string }> }) {
  const { ownerId } = use(params);
  return <FileExplorer folderId={null} ownerId={ownerId} />;
}
