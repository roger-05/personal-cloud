'use client';

import { useParams } from 'next/navigation';
import { LocalExplorer } from '@/components/linked/LocalExplorer';

export default function LinkedFolderPage() {
  const { linkId } = useParams<{ linkId: string }>();
  return <LocalExplorer linkId={linkId} />;
}
