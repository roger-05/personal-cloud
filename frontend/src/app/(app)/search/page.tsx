'use client';

import Link from 'next/link';
import { useRouter, useSearchParams } from 'next/navigation';
import { Suspense, useEffect, useState, type FormEvent } from 'react';
import { Icon } from '@/components/Icon';
import { toFileItem, useFileDialogs } from '@/components/files/useFileDialogs';
import { api, ApiError, downloadUrl, type SearchItem, type SearchResult } from '@/lib/api';
import { CATEGORY_LABELS, categoryIcon } from '@/lib/fileKinds';
import { formatBytes, formatRelative } from '@/lib/format';

const PAGE = 25;
const TYPES = ['image', 'video', 'audio', 'pdf', 'document', 'spreadsheet', 'presentation', 'archive', 'text', 'other', 'folder'];
type Scope = 'all' | 'root' | 'folder' | 'folder-direct';

export default function SearchPage() {
  return (
    <Suspense
      fallback={
        <p className="muted" role="status">
          Loading…
        </p>
      }
    >
      <SearchInner />
    </Suspense>
  );
}

function scopeFromParams(p: URLSearchParams): Scope {
  const f = p.get('folder_id');
  if (!f) return 'all';
  if (f === 'root') return 'root';
  return p.get('recursive') === 'false' ? 'folder-direct' : 'folder';
}

function SearchInner() {
  const router = useRouter();
  const sp = useSearchParams();
  const urlKey = sp.toString();
  const folderFromUrl = sp.get('folder_id') && sp.get('folder_id') !== 'root' ? sp.get('folder_id')! : null;

  const [q, setQ] = useState(sp.get('q') ?? '');
  const [type, setType] = useState(sp.get('type') ?? '');
  const [ext, setExt] = useState(sp.get('ext') ?? '');
  const [after, setAfter] = useState(sp.get('modified_after') ?? '');
  const [before, setBefore] = useState(sp.get('modified_before') ?? '');
  const [sort, setSort] = useState(sp.get('sort') ?? 'name');
  const [order, setOrder] = useState(sp.get('order') ?? 'asc');
  const [scope, setScope] = useState<Scope>(scopeFromParams(sp));

  const [result, setResult] = useState<SearchResult | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    const p = new URLSearchParams(urlKey);
    setQ(p.get('q') ?? '');
    setType(p.get('type') ?? '');
    setExt(p.get('ext') ?? '');
    setAfter(p.get('modified_after') ?? '');
    setBefore(p.get('modified_before') ?? '');
    setSort(p.get('sort') ?? 'name');
    setOrder(p.get('order') ?? 'asc');
    setScope(scopeFromParams(p));
  }, [urlKey]);

  const offset = Number(sp.get('offset') ?? 0) || 0;

  useEffect(() => {
    const p = new URLSearchParams(urlKey);
    let cancelled = false;
    setResult(null);
    setError(null);
    api
      .search({
        q: p.get('q') ?? undefined,
        type: p.get('type') ?? undefined,
        ext: p.get('ext') ?? undefined,
        folder_id: p.get('folder_id') ?? undefined,
        recursive: p.get('recursive') === null ? undefined : p.get('recursive') === 'true',
        modified_after: p.get('modified_after') ?? undefined,
        modified_before: p.get('modified_before') ?? undefined,
        sort: (p.get('sort') as 'name' | 'size' | 'modified') ?? undefined,
        order: (p.get('order') as 'asc' | 'desc') ?? undefined,
        limit: PAGE,
        offset: Number(p.get('offset') ?? 0) || 0,
      })
      .then((r) => !cancelled && setResult(r))
      .catch((e) => !cancelled && setError(e instanceof ApiError ? Object.values(e.details)[0] ?? e.message : 'The search failed.'));
    return () => {
      cancelled = true;
    };
  }, [urlKey]);

  const dialogs = useFileDialogs(() => router.refresh());

  function go(next: { q?: string; type?: string; ext?: string; after?: string; before?: string; sort?: string; order?: string; scope?: Scope; offset?: number }) {
    const v = {
      q, type, ext, after, before, sort, order, scope, offset: 0, ...next,
    };
    const p = new URLSearchParams();
    if (v.q.trim()) p.set('q', v.q.trim());
    if (v.type) p.set('type', v.type);
    if (v.ext.trim()) p.set('ext', v.ext.trim());
    if (v.after) p.set('modified_after', v.after);
    if (v.before) p.set('modified_before', v.before);
    if (v.sort !== 'name') p.set('sort', v.sort);
    if (v.order !== 'asc') p.set('order', v.order);
    if (v.scope === 'root') {
      p.set('folder_id', 'root');
      p.set('recursive', 'false');
    } else if ((v.scope === 'folder' || v.scope === 'folder-direct') && folderFromUrl) {
      p.set('folder_id', folderFromUrl);
      if (v.scope === 'folder-direct') p.set('recursive', 'false');
    }
    if (v.offset) p.set('offset', String(v.offset));
    router.push(`/search${p.toString() ? `?${p.toString()}` : ''}`);
  }

  function submit(e: FormEvent) {
    e.preventDefault();
    go({});
  }

  const activeFilters = [type, ext, after, before, scope !== 'all' ? scope : ''].filter(Boolean).length;
  function clear() {
    router.push(q.trim() ? `/search?q=${encodeURIComponent(q.trim())}` : '/search');
  }

  function open(it: SearchItem) {
    if (it.kind === 'folder') router.push(`/files/${it.id}`);
    else dialogs.open('preview', toFileItem(it));
  }

  return (
    <>
      <header className="page-head">
        <h1>Search</h1>
        <p className="muted">Find files and folders by name, type, date and location.</p>
      </header>

      <form className="panel search-form" role="search" onSubmit={submit}>
        <div className="search-main">
          <label className="field-inline grow">
            <span className="sr-only">Name contains</span>
            <input type="search" value={q} onChange={(e) => setQ(e.target.value)} placeholder="Name contains…" maxLength={255} aria-label="Name contains" />
          </label>
          <button type="submit" className="btn btn-primary btn-with-icon">
            <Icon name="search" size={16} />
            <span>Search</span>
          </button>
        </div>
        <div className="search-filters">
          <label className="field-inline">
            <span>Type</span>
            <select value={type} onChange={(e) => { setType(e.target.value); go({ type: e.target.value }); }}>
              <option value="">Any</option>
              {TYPES.map((t) => (
                <option key={t} value={t}>{CATEGORY_LABELS[t]}</option>
              ))}
            </select>
          </label>
          <label className="field-inline">
            <span>Extension</span>
            <input value={ext} onChange={(e) => setExt(e.target.value)} placeholder="e.g. pdf" maxLength={16} size={8} disabled={type === 'folder'} />
          </label>
          <label className="field-inline">
            <span>Modified after</span>
            <input type="date" value={after} onChange={(e) => setAfter(e.target.value)} max={before || undefined} />
          </label>
          <label className="field-inline">
            <span>Modified before</span>
            <input type="date" value={before} onChange={(e) => setBefore(e.target.value)} min={after || undefined} />
          </label>
          <label className="field-inline">
            <span>Location</span>
            <select value={scope} onChange={(e) => { const s = e.target.value as Scope; setScope(s); go({ scope: s }); }}>
              <option value="all">Everywhere</option>
              <option value="root">Top level only</option>
              {folderFromUrl && <option value="folder">Selected folder and subfolders</option>}
              {folderFromUrl && <option value="folder-direct">Selected folder only</option>}
            </select>
          </label>
          <label className="field-inline">
            <span>Sort by</span>
            <select value={sort} onChange={(e) => { setSort(e.target.value); go({ sort: e.target.value }); }}>
              <option value="name">Name</option>
              <option value="size">Size</option>
              <option value="modified">Date modified</option>
            </select>
          </label>
          <label className="field-inline">
            <span>Order</span>
            <select value={order} onChange={(e) => { setOrder(e.target.value); go({ order: e.target.value }); }}>
              <option value="asc">{sort === 'name' ? 'A → Z' : sort === 'size' ? 'Smallest first' : 'Oldest first'}</option>
              <option value="desc">{sort === 'name' ? 'Z → A' : sort === 'size' ? 'Largest first' : 'Newest first'}</option>
            </select>
          </label>
          {activeFilters > 0 && (
            <button type="button" className="btn btn-quiet" onClick={clear}>
              Clear filters ({activeFilters})
            </button>
          )}
        </div>
      </form>

      <section className="panel" aria-label="Search results" aria-live="polite">
        {error ? (
          <p className="field-error" role="alert">{error}</p>
        ) : result === null ? (
          <p className="muted" role="status">Searching…</p>
        ) : result.items.length === 0 ? (
          <p className="empty">Nothing matches. Try a shorter name or remove a filter.</p>
        ) : (
          <>
            <p className="muted trash-summary" role="status">
              {result.total} {result.total === 1 ? 'result' : 'results'}
              {result.total > PAGE && ` · showing ${offset + 1}–${offset + result.items.length}`}
            </p>
            <ul className="result-list">
              {result.items.map((it) => (
                <li key={`${it.kind}:${it.id}`} className="result-row">
                  <button type="button" className="result-main" onClick={() => open(it)}>
                    <Icon name={categoryIcon(it.category)} size={22} className={it.kind === 'folder' ? 'icon-folder' : 'icon-file'} />
                    <span className="result-text">
                      <span className="result-name" title={it.name}>{it.name}</span>
                      <span className="muted result-sub">
                        {it.kind === 'folder' ? 'Folder' : `${formatBytes(it.size_bytes)} · ${CATEGORY_LABELS[it.category] ?? 'File'}`} · modified {formatRelative(it.updated_at)}
                      </span>
                    </span>
                  </button>
                  <Link className="result-path muted" href={it.parent_id ? `/files/${it.parent_id}` : '/files'} title="Open the containing folder">
                    {it.path}
                  </Link>
                  <span className="result-actions">
                    {it.kind === 'file' && (
                      <>
                        <a className="icon-btn" href={downloadUrl(it.id)} download={it.name} aria-label={`Download ${it.name}`} title="Download">
                          <Icon name="download" size={18} />
                        </a>
                        <button type="button" className="icon-btn" aria-label={`Share ${it.name}`} title="Share" onClick={() => dialogs.open('share', toFileItem(it))}>
                          <Icon name="link" size={18} />
                        </button>
                        <button type="button" className="icon-btn" aria-label={`Version history of ${it.name}`} title="Version history" onClick={() => dialogs.open('versions', toFileItem(it))}>
                          <Icon name="history" size={18} />
                        </button>
                      </>
                    )}
                  </span>
                </li>
              ))}
            </ul>
            {result.total > PAGE && (
              <nav className="pager" aria-label="Result pages">
                <button type="button" className="btn btn-quiet" disabled={offset === 0} onClick={() => go({ offset: Math.max(0, offset - PAGE) })}>
                  Previous
                </button>
                <button type="button" className="btn btn-quiet" disabled={offset + PAGE >= result.total} onClick={() => go({ offset: offset + PAGE })}>
                  Next
                </button>
              </nav>
            )}
          </>
        )}
      </section>
      {dialogs.node}
    </>
  );
}
