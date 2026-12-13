'use client';

import { useState } from 'react';
import { Icon } from '@/components/Icon';

export function CopyButton({ text, label = 'Copy link' }: { text: string; label?: string }) {
  const [state, setState] = useState<'idle' | 'copied' | 'failed'>('idle');

  async function copy() {
    try {
      await navigator.clipboard.writeText(text);
      setState('copied');
    } catch {
      setState('failed'); // Clipboard API needs a secure context; the field stays selectable.
    }
    setTimeout(() => setState('idle'), 2500);
  }

  return (
    <button type="button" className="btn btn-quiet btn-with-icon" onClick={() => void copy()}>
      <Icon name={state === 'copied' ? 'check' : 'copy'} size={16} />
      <span role="status">{state === 'copied' ? 'Copied' : state === 'failed' ? 'Select and copy' : label}</span>
    </button>
  );
}
