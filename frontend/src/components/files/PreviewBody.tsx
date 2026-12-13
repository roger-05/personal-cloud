'use client';

import { useEffect, useState } from 'react';
import dynamic from 'next/dynamic';
import { Icon } from '@/components/Icon';
import { ApiError, type Preview } from '@/lib/api';

const PdfViewer = dynamic(() => import('./PdfViewer').then((m) => m.PdfViewer), { ssr: false });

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
  const [mediaFailed, setMediaFailed] = useState(false);
  // Touch devices cannot show PDFs in an iframe; null until the browser has been asked.
  const [touch, setTouch] = useState<boolean | null>(null);
  useEffect(() => {
    setTouch(window.matchMedia('(pointer: coarse), (max-width: 700px)').matches);
  }, []);

  useEffect(() => {
    let cancelled = false;
    setPreview(null);
    setError(null);
    setImageFailed(false);
    setMediaFailed(false);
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
  if (preview.kind === 'audio' || preview.kind === 'video') {
    if (mediaFailed) {
      return (
        <div className="preview-empty" role="alert">
          <Icon name="file" size={34} />
          <strong>This browser cannot play this file</strong>
          <span className="muted">The format or codec is not supported here. Download the file to play it in another app.</span>
        </div>
      );
    }
    const props = { controls: true, preload: 'metadata' as const, src: inlineSrc, onError: () => setMediaFailed(true), 'aria-label': `Playback of ${name}` };
    return preview.kind === 'video' ? (
      <video className="preview-video" playsInline {...props} />
    ) : (
      <audio className="preview-audio" {...props} />
    );
  }
  if (preview.kind === 'pdf') {
    if (touch === null) return null;
    return touch ? <PdfViewer src={inlineSrc} name={name} /> : <iframe className="preview-pdf" src={inlineSrc} title={`Preview of ${name}`} />;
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
