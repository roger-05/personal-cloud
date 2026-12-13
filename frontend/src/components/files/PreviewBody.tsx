'use client';

import { useEffect, useState } from 'react';
import { Icon } from '@/components/Icon';
import { ApiError, type Preview } from '@/lib/api';

const REASONS: Record<string, string> = {
  unsupported_type: 'This type of file cannot be previewed.',
  binary: 'This file contains binary data, so it cannot be shown as text.',
  too_large: 'This file is too large to preview.',
  unreadable: 'The contents of this file could not be read for a preview.',
};

// Renders a file preview.
export function PreviewBody({
  load,
  inlineSrc,
  name,
}: {
  load: () => Promise<Preview>;
  inlineSrc: string;
  name: string;
}) {
  const [preview, setPreview] = useState<Preview | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [imageFailed, setImageFailed] = useState(false);

  useEffect(() => {
    let cancelled = false;
    setPreview(null);
    setError(null);
    setImageFailed(false);
    load()
      .then((p) => !cancelled && setPreview(p))
      .catch((e) => {
        if (!cancelled) setError(e instanceof ApiError ? e.message : 'The preview could not be loaded.');
      });
    return () => {
      cancelled = true;
    };
    // `load` is stable per file/link; re-running on identity change would loop.
  }, [inlineSrc]);

  if (error) {
    return (
      <div className="preview-empty" role="alert">
        <Icon name="alert" size={30} />
        <strong>Preview unavailable</strong>
        <span className="muted">{error}</span>
      </div>
    );
  }
  if (!preview) {
    return (
      <p className="muted preview-empty" role="status">
        Loading preview…
      </p>
    );
  }
  if (!preview.supported || preview.kind === 'none') {
    return (
      <div className="preview-empty">
        <Icon name="file" size={34} />
        <strong>No preview available</strong>
        <span className="muted">{REASONS[preview.reason ?? 'unsupported_type']}</span>
      </div>
    );
  }
  if (preview.kind === 'image') {
    return imageFailed ? (
      <div className="preview-empty" role="alert">
        <Icon name="image" size={34} />
        <strong>The image could not be displayed</strong>
      </div>
    ) : (
      <img className="preview-image" src={inlineSrc} alt={name} onError={() => setImageFailed(true)} />
    );
  }
  if (preview.kind === 'pdf') {
    return <iframe className="preview-pdf" src={inlineSrc} title={`Preview of ${name}`} />;
  }
  return (
    <div className="preview-text-wrap">
      {preview.kind === 'document' && (
        <p className="muted preview-note">Text content only. Formatting, images and tables are not shown.</p>
      )}
      <pre className="preview-text" tabIndex={0} aria-label={`Contents of ${name}`}>
        {preview.text || '(empty)'}
      </pre>
      {preview.truncated && <p className="muted preview-note">Showing the beginning of the file. Download it to see everything.</p>}
    </div>
  );
}
