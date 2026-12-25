'use client';

import Link from 'next/link';
import { useCallback, useEffect, useRef, useState } from 'react';
import { Icon } from '@/components/Icon';
import { api, localContentUrl, type LocalEntry, type LocalLinkDetails } from '@/lib/api';
import { iconFor } from '@/lib/fileKinds';
import { formatBytes } from '@/lib/format';
import { Modal, errorText } from '@/components/files/Dialogs';
import { PreviewBody } from '@/components/files/PreviewBody';
import { ContextMenu, type MenuEntry } from '@/components/files/ContextMenu';

export function LocalExplorer({ linkId }: { linkId: string }) {
  const [link, setLink] = useState<LocalLinkDetails | null>(null);
  const [entries, setEntries] = useState<LocalEntry[]>([]);
  const [path, setPath] = useState('');
  const [view, setView] = useState<'grid' | 'list'>('grid');
  const [preview, setPreview] = useState<LocalEntry | null>(null);
  const [selected, setSelected] = useState<string | null>(null);
  const [menu, setMenu] = useState<{ x: number; y: number; entry: LocalEntry } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const seq = useRef(0);

  const loadLink = useCallback(async () => {
    try {
      const response = await api.localLink(linkId);
      setLink(response.link);
      setError(null);
      if (!response.link.dir) {
        setEntries([{ name: response.link.name, dir: false, size_bytes: response.link.size_bytes }]);
      }
    } catch (e) {
      setError(errorText(e));
    } finally {
      setLoading(false);
    }
  }, [linkId]);

  useEffect(() => {
    setLink(null);
    setEntries([]);
    setPath('');
    setPreview(null);
    setSelected(null);
    setMenu(null);
    setError(null);
    setLoading(true);
    void loadLink();
  }, [loadLink]);

  useEffect(() => {
    if (!link?.dir) return;
    const current = ++seq.current;
    setLoading(true);
    api.localContents(linkId, path).then(({ entries: found }) => {
      if (current !== seq.current) return;
      setEntries(found);
      setError(null);
      setLoading(false);
    }).catch((e) => {
      if (current !== seq.current) return;
      setError(errorText(e));
      setLoading(false);
    });
    return () => {
      seq.current++;
    };
  }, [link?.dir, linkId, path]);

  const navigateTo = (target: string) => {
    setPath(target);
    setSelected(null);
    setMenu(null);
  };
  const openItem = (entry: LocalEntry) => {
    setSelected(entry.name);
    if (entry.dir) {
      navigateTo(path ? `${path}/${entry.name}` : entry.name);
    } else {
      setPreview(entry);
    }
  };
  const closeMenu = useCallback(() => setMenu(null), []);
  function actionsFor(entry: LocalEntry): MenuEntry[] {
    if (entry.dir) return [{ label: 'Open', icon: 'folder', onSelect: () => openItem(entry) }];
    return [
      { label: 'Preview', icon: 'eye', onSelect: () => setPreview(entry) },
      { label: 'Download', icon: 'download', onSelect: () => triggerDownload(entry) },
    ];
  }
  function triggerDownload(entry: LocalEntry) {
    if (!link) return;
    const a = document.createElement('a');
    a.href = localContentUrl(link.id, previewPath(link, path, entry.name), true);
    a.download = entry.name;
    a.rel = 'noopener';
    document.body.appendChild(a);
    a.click();
    a.remove();
  }
  function showMenu(event: React.MouseEvent, entry: LocalEntry) {
    event.preventDefault();
    event.stopPropagation();
    setSelected(entry.name);
    setMenu({ x: event.clientX, y: event.clientY, entry });
  }
  function openMenuAt(x: number, y: number, entry: LocalEntry) {
    setSelected(entry.name);
    setMenu({ x, y, entry });
  }
  function moreButton(entry: LocalEntry) {
    return (
      <button
        type="button"
        className="icon-btn icon-btn-sm more-btn"
        aria-label={`Actions for ${entry.name}`}
        aria-haspopup="menu"
        onClick={(event) => {
          event.stopPropagation();
          const rect = event.currentTarget.getBoundingClientRect();
          openMenuAt(rect.right, rect.bottom + 4, entry);
        }}
        onDoubleClick={(event) => event.stopPropagation()}
      >
        <Icon name="dots" size={18} />
      </button>
    );
  }
  function itemProps(entry: LocalEntry) {
    return {
      'data-item': '',
      role: 'listitem' as const,
      tabIndex: 0,
      'aria-current': selected === entry.name ? ('true' as const) : undefined,
      className: selected === entry.name ? 'selected ' : '',
      onClick: () => setSelected(entry.name),
      onDoubleClick: () => openItem(entry),
      onKeyDown: (event: React.KeyboardEvent) => {
        if (event.key === 'Enter') {
          event.preventDefault();
          openItem(entry);
        } else if (['ArrowRight', 'ArrowDown', 'ArrowLeft', 'ArrowUp'].includes(event.key)) {
          event.preventDefault();
          const all = Array.from(document.querySelectorAll<HTMLElement>('[data-item]'));
          const index = all.indexOf(event.currentTarget as HTMLElement);
          const step = event.key === 'ArrowRight' || event.key === 'ArrowDown' ? 1 : -1;
          all[Math.min(all.length - 1, Math.max(0, index + step))]?.focus();
        }
      },
      onContextMenu: (event: React.MouseEvent) => showMenu(event, entry),
    };
  }

  if (loading && !link) {
    return <p className="muted" role="status">Loading local files…</p>;
  }
  if (error && !link) {
    return (
      <section className="panel" role="alert">
        <h1>Could not open this Local link</h1>
        <p className="muted">{error}</p>
        <Link className="btn btn-primary" href="/linked">Back to Local</Link>
      </section>
    );
  }
  if (!link) return null;

  return (
    <>
      <header className="explorer-head">
        <nav className="crumbs" aria-label="Local folder path">
          <Link href="/linked" className="crumb">Local</Link>
          <Icon name="chevron" size={14} />
          {path ? (
            <button type="button" className="crumb" onClick={() => navigateTo('')}>{link.name}</button>
          ) : (
            <h1 className="crumb-current" aria-current="page">{link.name}</h1>
          )}
          {path.split('/').filter(Boolean).map((part, index, parts) => {
            const target = parts.slice(0, index + 1).join('/');
            const last = index === parts.length - 1;
            return (
              <span className="crumb-wrap" key={target}>
                <Icon name="chevron" size={14} />
                {last ? (
                  <h1 className="crumb-current" aria-current="page">{part}</h1>
                ) : (
                  <button type="button" className="crumb" onClick={() => navigateTo(target)}>{part}</button>
                )}
              </span>
            );
          })}
        </nav>
        <div className="toolbar">
          <div className="segmented" role="group" aria-label="View">
            <button type="button" aria-pressed={view === 'grid'} aria-label="Grid view" title="Grid view" onClick={() => setView('grid')}>
              <Icon name="tiles" size={18} />
            </button>
            <button type="button" aria-pressed={view === 'list'} aria-label="List view" title="List view" onClick={() => setView('list')}>
              <Icon name="list" size={18} />
            </button>
          </div>
        </div>
      </header>
      {error && <p className="field-error" role="alert">{error}</p>}
      <div
        className="explorer-body"
        aria-label="Local files"
        onClick={(event) => {
          if (event.target === event.currentTarget) setSelected(null);
        }}
      >
        {loading ? (
          <p className="muted explorer-note" role="status">Loading…</p>
        ) : entries.length === 0 ? (
          <div className="explorer-empty">
            <Icon name="folder" size={34} />
            <strong>This folder is empty</strong>
          </div>
        ) : view === 'grid' ? (
          <div
            className="file-grid"
            role="list"
            aria-label="Files and folders"
            onClick={(event) => {
              if (event.target === event.currentTarget) setSelected(null);
            }}
          >
            {entries.map((entry) => {
              const props = itemProps(entry);
              return (
                <div key={entry.name} {...props} className={`${props.className}file-card`}>
                  <div className="card-top">
                    <Icon
                      name={entry.dir ? 'folder' : iconFor('', entry.name)}
                      size={34}
                      className={entry.dir ? 'icon-folder' : 'icon-file'}
                    />
                    {moreButton(entry)}
                  </div>
                  <span className="card-name" title={entry.name}>{entry.name}</span>
                  <span className="card-meta muted">{entry.dir ? 'Folder' : formatBytes(entry.size_bytes)}</span>
                </div>
              );
            })}
          </div>
        ) : (
          <div
            className="file-list"
            role="list"
            aria-label="Files and folders"
            onClick={(event) => {
              if (event.target === event.currentTarget) setSelected(null);
            }}
          >
            <div className="list-head" aria-hidden="true">
              <span>Name</span><span>Size</span><span>Modified</span><span />
            </div>
            {entries.map((entry) => {
              const props = itemProps(entry);
              return (
                <div
                  key={entry.name}
                  {...props}
                  className={`${props.className}file-row`}
                >
                  <span className="row-name">
                    <Icon
                      name={entry.dir ? 'folder' : iconFor('', entry.name)}
                      size={20}
                      className={entry.dir ? 'icon-folder' : 'icon-file'}
                    />
                    <span className="row-name-text">{entry.name}</span>
                  </span>
                  <span className="row-size muted">{entry.dir ? '—' : formatBytes(entry.size_bytes)}</span>
                  <span className="row-date muted">—</span>
                  {moreButton(entry)}
                </div>
              );
            })}
          </div>
        )}
      </div>

      {preview && (
        <Modal title={preview.name} onClose={() => setPreview(null)} wide>
          <div className="modal-body preview-modal">
            <div className="preview-bar">
              <span className="muted">{formatBytes(preview.size_bytes)}</span>
              <a className="btn btn-primary btn-with-icon" href={localContentUrl(link.id, previewPath(link, path, preview.name), true)} download={preview.name}>
                <Icon name="download" size={16} />
                <span>Download</span>
              </a>
            </div>
            <div className="preview-stage">
              <PreviewBody
                name={preview.name}
                inlineSrc={localContentUrl(link.id, previewPath(link, path, preview.name))}
                load={() => api.localPreview(link.id, previewPath(link, path, preview.name)).then((r) => r.preview)}
              />
            </div>
          </div>
        </Modal>
      )}
      {menu && (
        <ContextMenu
          x={menu.x}
          y={menu.y}
          entries={actionsFor(menu.entry)}
          label={`Actions for ${menu.entry.name}`}
          onClose={closeMenu}
        />
      )}
    </>
  );
}

function joined(parent: string, child: string) {
  return parent ? `${parent}/${child}` : child;
}

function previewPath(link: LocalLinkDetails, parent: string, name: string) {
  return link.dir ? joined(parent, name) : '';
}
