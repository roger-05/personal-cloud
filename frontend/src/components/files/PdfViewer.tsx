'use client';

import { useEffect, useRef, useState } from 'react';

// Phones cannot show a PDF inside an iframe (iOS Safari shows only page 1, Android Chrome shows nothing), so on touch
// devices the pages are drawn onto canvases with pdf.js. It is bundled with the app and loaded only when a PDF is opened.
// Pages are rendered while they are near the screen and released again afterwards, to stay within phone memory limits.
export function PdfViewer({ src, name }: { src: string; name: string }) {
  const host = useRef<HTMLDivElement>(null);
  const [status, setStatus] = useState<'loading' | 'ready' | 'error'>('loading');

  useEffect(() => {
    let cancelled = false;
    let destroy: (() => Promise<void>) | null = null;
    const observers: IntersectionObserver[] = [];
    const slots = new Map<Element, { render: () => void; release: () => void }>();

    (async () => {
      try {
        const pdfjs = await import('pdfjs-dist/legacy/build/pdf.mjs');
        pdfjs.GlobalWorkerOptions.workerSrc = new URL('pdfjs-dist/legacy/build/pdf.worker.min.mjs', import.meta.url).toString();
        const task = pdfjs.getDocument({
          url: src,
          withCredentials: true,
          cMapUrl: '/pdfjs/cmaps/',
          cMapPacked: true,
          standardFontDataUrl: '/pdfjs/standard_fonts/',
        });
        destroy = () => task.destroy();
        const doc = await task.promise;
        const el = host.current;
        if (cancelled || !el) return;

        const width = el.clientWidth || 320;
        const dpr = Math.min(window.devicePixelRatio || 1, 2);
        const first = (await doc.getPage(1)).getViewport({ scale: 1 });
        el.replaceChildren();
        setStatus('ready');

        const observer = new IntersectionObserver(
          (entries) => {
            for (const entry of entries) {
              const page = slots.get(entry.target);
              if (entry.isIntersecting) page?.render();
              else page?.release();
            }
          },
          { root: el.closest('.preview-stage'), rootMargin: '100% 0px' },
        );
        observers.push(observer);

        for (let n = 1; n <= doc.numPages; n++) {
          const slot = document.createElement('div');
          slot.className = 'pdf-page';
          slot.style.height = `${Math.round((width * first.height) / first.width)}px`;
          let canvas: HTMLCanvasElement | null = null;
          let busy = false;
          const render = async () => {
            if (canvas || busy || cancelled) return;
            busy = true;
            try {
              const page = await doc.getPage(n);
              const base = page.getViewport({ scale: 1 });
              const viewport = page.getViewport({ scale: (width / base.width) * dpr });
              const c = document.createElement('canvas');
              c.width = Math.floor(viewport.width);
              c.height = Math.floor(viewport.height);
              c.setAttribute('role', 'img');
              c.setAttribute('aria-label', `${name}, page ${n} of ${doc.numPages}`);
              await page.render({ canvasContext: c.getContext('2d')!, viewport }).promise;
              if (cancelled) return;
              slot.style.height = `${Math.round((width * base.height) / base.width)}px`;
              slot.replaceChildren(c);
              canvas = c;
            } catch {
              // A page that cannot be drawn stays blank; the others still work.
            } finally {
              busy = false;
            }
          };
          const release = () => {
            if (!canvas) return;
            canvas.width = canvas.height = 0; // frees the bitmap memory
            canvas.remove();
            canvas = null;
          };
          slots.set(slot, { render, release });
          el.appendChild(slot);
          observer.observe(slot);
        }
      } catch {
        if (!cancelled) setStatus('error');
      }
    })();

    return () => {
      cancelled = true;
      observers.forEach((o) => o.disconnect());
      void destroy?.();
    };
  }, [src, name]);

  return (
    <div className="pdf-viewer">
      {status === 'loading' && <p className="muted preview-empty" role="status">Loading PDF…</p>}
      {status === 'error' && (
        <div className="preview-empty" role="alert">
          <strong>The PDF could not be displayed</strong>
          <span className="muted">Download the file to open it in another app.</span>
        </div>
      )}
      <div ref={host} className="pdf-pages" hidden={status !== 'ready'} />
    </div>
  );
}
