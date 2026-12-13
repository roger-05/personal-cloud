'use client';

import { use } from 'react';
import { FileExplorer } from '@/components/files/FileExplorer';

/** The top level of another user's files (read-only unless you are an administrator). */
export default function OwnerRootPage({ params }: { params: Promise<{ ownerId: string }> }) {
  const { ownerId } = use(params);
  return <FileExplorer folderId={null} ownerId={ownerId} />;
}
