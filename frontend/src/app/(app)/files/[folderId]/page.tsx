'use client';

import { use } from 'react';
import { FileExplorer } from '@/components/files/FileExplorer';

export default function FolderPage({ params }: { params: Promise<{ folderId: string }> }) {
  const { folderId } = use(params);
  return <FileExplorer folderId={folderId} />;
}
