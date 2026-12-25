'use client';

import { useRouter } from 'next/navigation';
import { useCallback, useEffect, useState } from 'react';
import { Icon } from '@/components/Icon';
import { api, localLinksChangedEvent, type LocalLink } from '@/lib/api';
import { useAuth } from '@/lib/auth';
import { iconFor } from '@/lib/fileKinds';
import { formatBytes } from '@/lib/format';
import { Modal, errorText } from '@/components/files/Dialogs';
import { ContextMenu, type MenuEntry } from '@/components/files/ContextMenu';
import { LocalAccessDialog } from './LocalAccessDialog';

export function LocalLinksPage() {
  const router = useRouter();
  const { state } = useAuth();
  const isAdmin = state.status === 'authenticated' && state.user.role === 'admin';
  const [links, setLinks] = useState<LocalLink[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);
  const [manage, setManage] = useState<LocalLink | null>(null);
  const [selected, setSelected] = useState<string | null>(null);
  const [menu, setMenu] = useState<{ x: number; y: number; link: LocalLink } | null>(null);

  const load = useCallback(async () => {
    try {
      setLinks((await api.localLinks()).links);
      setError(null);
      window.dispatchEvent(new Event(localLinksChangedEvent));
    } catch (e) {
      setError(errorText(e));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const closeMenu = useCallback(() => setMenu(null), []);

  function activate(link: LocalLink) {
    if (!link.available) {
      setError('This linked source is unavailable on the server.');
      return;
    }
    router.push(`/linked/${encodeURIComponent(link.id)}`);
  }

  async function unlink(link: LocalLink) {
    try {
      await api.deleteLocalLink(link.id);
      await load();
    } catch (e) {
      setError(errorText(e));
    }
  }

  function actionsFor(link: LocalLink): MenuEntry[] {
    return [
      ...(link.can_manage ? [{ label: 'Manage access…', icon: 'users' as const, onSelect: () => setManage(link) }] : []),
      ...(isAdmin && link.can_manage
        ? [{ label: 'Unlink', icon: 'trash' as const, danger: true, onSelect: () => void unlink(link) }]
        : []),
    ];
  }

  function showMenu(event: React.MouseEvent, link: LocalLink) {
    const entries = actionsFor(link);
    if (entries.length === 0) return;
    event.preventDefault();
    event.stopPropagation();
    setSelected(link.id);
    setMenu({ x: event.clientX, y: event.clientY, link });
  }

  function itemProps(link: LocalLink) {
    return {
      'data-item': '',
      role: 'listitem' as const,
      tabIndex: 0,
      'aria-current': selected === link.id ? ('true' as const) : undefined,
      className: selected === link.id ? 'selected ' : '',
      onClick: () => setSelected(link.id),
      onDoubleClick: () => activate(link),
      onKeyDown: (event: React.KeyboardEvent) => {
        if (event.key === 'Enter') {
          event.preventDefault();
          activate(link);
        } else if (['ArrowRight', 'ArrowDown', 'ArrowLeft', 'ArrowUp'].includes(event.key)) {
          event.preventDefault();
          const all = Array.from(document.querySelectorAll<HTMLElement>('[data-item]'));
          const index = all.indexOf(event.currentTarget as HTMLElement);
          const step = event.key === 'ArrowRight' || event.key === 'ArrowDown' ? 1 : -1;
          all[Math.min(all.length - 1, Math.max(0, index + step))]?.focus();
        }
      },
      onContextMenu: (event: React.MouseEvent) => showMenu(event, link),
    };
  }

  return (
    <>
      <header className="page-head page-head-row">
        <div>
          <h1>Local</h1>
          <p className="muted">Linked server files are private to you unless you share them.</p>
        </div>
        {isAdmin && (
          <button type="button" className="btn btn-primary btn-with-icon" onClick={() => setAdding(true)}>
            <Icon name="folder-plus" size={18} />
            <span>Add folder or files</span>
          </button>
        )}
      </header>

      {error && <p className="field-error" role="alert">{error}</p>}
      <section className="explorer-body" aria-label="Local files">
        {links.length === 0 ? (
          <div className="explorer-empty">
            <Icon name="folder" size={34} />
            <strong>Nothing linked yet</strong>
            <span className="muted">{isAdmin ? 'Add a folder or files from the server.' : 'Nothing has been shared with you.'}</span>
          </div>
        ) : (
          <div className="file-grid" role="list" aria-label="Linked files and folders">
            {links.map((link) => {
              const name = link.name;
              const props = itemProps(link);
              const actions = actionsFor(link);
              return (
                <div key={link.id} {...props} className={`${props.className}file-card`}>
                  <div className="card-top">
                    <Icon name={link.dir ? 'folder' : iconFor('', name)} size={34} className={link.dir ? 'icon-folder' : 'icon-file'} />
                    {actions.length > 0 && (
                      <button
                        type="button"
                        className="icon-btn icon-btn-sm more-btn"
                        aria-label={`Actions for ${name}`}
                        aria-haspopup="menu"
                        onClick={(event) => {
                          event.stopPropagation();
                          const rect = event.currentTarget.getBoundingClientRect();
                          setMenu({ x: rect.right, y: rect.bottom + 4, link });
                        }}
                        onDoubleClick={(event) => event.stopPropagation()}
                      >
                        <Icon name="dots" size={18} />
                      </button>
                    )}
                  </div>
                  <span className="card-name" title={link.path}>{name}</span>
                  <span className="card-meta muted">
                    {!link.available ? 'Source unavailable' : link.path === '.' ? 'Server root' : `/${link.path}`}
                    {link.available && !link.dir ? ` · ${formatBytes(link.size_bytes)}` : ''}
                  </span>
                </div>
              );
            })}
          </div>
        )}
      </section>

      {adding && isAdmin && <LocalPicker onAdded={load} onClose={() => setAdding(false)} />}
      {menu && (
        <ContextMenu
          x={menu.x}
          y={menu.y}
          entries={actionsFor(menu.link)}
          label={`Actions for ${menu.link.name}`}
          onClose={closeMenu}
        />
      )}
      {manage && (
        <LocalAccessDialog
          link={manage}
          onSaved={load}
          onClose={() => setManage(null)}
        />
      )}
    </>
  );
}

function joinPath(parent: string, child: string) {
  return parent ? `${parent}/${child}` : child;
}

function LocalPicker({ onAdded, onClose }: { onAdded: () => Promise<void>; onClose: () => void }) {
  const [path, setPath] = useState('');
  const [entries, setEntries] = useState<Awaited<ReturnType<typeof api.browseLocal>>['entries'] | null>(null);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    let cancelled = false;
    setEntries(null);
    api.browseLocal(path).then(({ entries: found }) => {
      if (!cancelled) {
        setEntries(found);
        setError(null);
      }
    }).catch((e) => {
      if (!cancelled) setError(errorText(e));
    });
    return () => {
      cancelled = true;
    };
  }, [path]);

  function toggle(itemPath: string) {
    setSelected((current) => {
      const next = new Set(current);
      if (next.has(itemPath)) next.delete(itemPath);
      else next.add(itemPath);
      return next;
    });
  }

  async function addSelected() {
    setBusy(true);
    setError(null);
    for (const selectedPath of selected) {
      try {
        await api.createLocalLink(selectedPath);
      } catch (e) {
        await onAdded();
        setError(errorText(e));
        setBusy(false);
        return;
      }
    }
    await onAdded();
    onClose();
  }

  return (
    <Modal title="Add folder or files" onClose={onClose} wide>
      <div className="modal-body">
        <p className="muted">Choose items from the server folder configured for Local. They stay where they are.</p>
        <nav className="picker-crumbs" aria-label="Server folder path">
          <button type="button" className="crumb" onClick={() => setPath('')}>Server folder</button>
          {path.split('/').filter(Boolean).map((part, index, parts) => {
            const target = parts.slice(0, index + 1).join('/');
            return (
              <span className="crumb-wrap" key={target}>
                <Icon name="chevron" size={14} />
                <button type="button" className="crumb" onClick={() => setPath(target)}>{part}</button>
              </span>
            );
          })}
        </nav>
        {path && (
          <button type="button" className="btn btn-quiet" onClick={() => setPath(path.split('/').slice(0, -1).join('/'))}>
            Up
          </button>
        )}
        <div className="picker-list" role="group" aria-label="Select files and folders">
          {entries === null && !error && <p className="muted picker-note">Loading…</p>}
          {entries?.length === 0 && <p className="muted picker-note">No files or folders here.</p>}
          {entries?.map((entry) => {
            const itemPath = joinPath(path, entry.name);
            return (
              <div key={entry.name} className="picker-row">
                <input
                  type="checkbox"
                  checked={selected.has(itemPath)}
                  onChange={() => toggle(itemPath)}
                  aria-label={`Select ${entry.dir ? 'folder' : 'file'} ${entry.name}`}
                />
                <Icon
                  name={entry.dir ? 'folder' : iconFor('', entry.name)}
                  size={18}
                  className={entry.dir ? 'icon-folder' : 'icon-file'}
                />
                {entry.dir ? (
                  <button type="button" className="crumb" onClick={() => setPath(itemPath)}>{entry.name}</button>
                ) : (
                  <span className="row-name-text">{entry.name}</span>
                )}
                <span className="muted">{entry.dir ? '' : formatBytes(entry.size_bytes)}</span>
              </div>
            );
          })}
        </div>
        {error && <p className="field-error" role="alert">{error}</p>}
        <div className="modal-actions">
          <button type="button" className="btn btn-quiet" onClick={onClose}>Cancel</button>
          <button type="button" className="btn btn-primary" onClick={() => void addSelected()} disabled={busy || selected.size === 0}>
            {busy ? 'Adding…' : `Add selected${selected.size ? ` (${selected.size})` : ''}`}
          </button>
        </div>
      </div>
    </Modal>
  );
}

