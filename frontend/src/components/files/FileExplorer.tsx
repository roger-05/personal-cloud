'use client';

import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { useCallback, useEffect, useRef, useState } from 'react';
import { Icon } from '@/components/Icon';
import { api, ApiError, downloadUrl, type FileItem, type FolderContents, type FolderItem, type ParentId } from '@/lib/api';
import { iconFor } from '@/lib/fileKinds';
import { formatBytes, formatModified } from '@/lib/format';
import { useStorage } from '@/lib/storage';
import { useUploads } from '@/lib/uploads';
import { ContextMenu, type MenuEntry } from './ContextMenu';
import { ConfirmDialog, FolderPicker, NameDialog } from './Dialogs';
import { PreviewModal } from './PreviewModal';
import { PeopleBar } from './PeopleBar';
import { SearchBox } from './SearchBox';
import { ShareDialog } from './ShareDialog';
import { VersionHistoryDialog } from './VersionHistoryDialog';
import { UploadPanel } from './UploadPanel';

type Item = { kind: 'folder'; folder: FolderItem } | { kind: 'file'; file: FileItem };
type Dialog =
  | { type: 'newFolder' }
  | { type: 'rename'; item: Item }
  | { type: 'delete'; item: Item }
  | { type: 'move'; item: Item }
  | { type: 'copy'; file: FileItem }
  | { type: 'preview'; file: FileItem }
  | { type: 'share'; file: FileItem }
  | { type: 'versions'; file: FileItem };
type MenuState = { x: number; y: number; target: Item | null } | null;

const key = (i: Item) => (i.kind === 'folder' ? `d:${i.folder.id}` : `f:${i.file.id}`);
const nameOf = (i: Item) => (i.kind === 'folder' ? i.folder.name : i.file.name);

function triggerDownload(file: FileItem) {
  const a = document.createElement('a');
  a.href = downloadUrl(file.id);
  a.download = file.name;
  a.rel = 'noopener';
  document.body.appendChild(a);
  a.click();
  a.remove();
}

const hasFiles = (e: React.DragEvent) => Array.from(e.dataTransfer.types).includes('Files');

export function FileExplorer({ folderId, ownerId }: { folderId: ParentId; ownerId?: string }) {
  const router = useRouter();
  const { usage, refresh: refreshUsage } = useStorage();

  const [data, setData] = useState<FolderContents | null>(null);
  const [loadError, setLoadError] = useState<ApiError | null>(null);
  const [view, setView] = useState<'grid' | 'list'>('grid');
  const [selected, setSelected] = useState<string | null>(null);
  const [menu, setMenu] = useState<MenuState>(null);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [dragging, setDragging] = useState(false);
  const [dropFolder, setDropFolder] = useState<string | null>(null);
  const dragDepth = useRef(0);
  const fileInput = useRef<HTMLInputElement>(null);
  const seq = useRef(0);

  const canModify = data?.permissions.can_modify ?? false;
  const space = data?.owner ?? null;
  const isMine = space?.is_you ?? true;
  const rootHref = isMine || !space ? '/files' : `/files/owner/${space.id}`;
  // Only when creating at the top of someone else's space (an administrator) must the owner be named.
  const foreignRoot = (parent: ParentId) => (parent === null && space && !space.is_you ? space.id : undefined);

  // ---- view preference (read after mount to avoid a hydration mismatch) ----
  useEffect(() => {
    try {
      if (localStorage.getItem('pc-files-view') === 'list') setView('list');
    } catch {
    }
  }, []);
  function chooseView(v: 'grid' | 'list') {
    setView(v);
    try {
      localStorage.setItem('pc-files-view', v);
    } catch {
    }
  }

  const load = useCallback(async () => {
    const mine = ++seq.current;
    try {
      const c = await api.listFolder(folderId, ownerId);
      if (mine !== seq.current) return; // a newer navigation superseded this one
      setData(c);
      setLoadError(null);
    } catch (e) {
      if (mine !== seq.current) return;
      setLoadError(e instanceof ApiError ? e : new ApiError(0, 'unknown', 'Could not load this folder.'));
    }
  }, [folderId, ownerId]);

  useEffect(() => {
    setData(null);
    setSelected(null);
    setLoadError(null);
    void load();
  }, [load]);

  useEffect(() => {
    if (!notice) return;
    const t = setTimeout(() => setNotice(null), 6000);
    return () => clearTimeout(t);
  }, [notice]);

  const uploads = useUploads({
    availableBytes: () => (usage && isMine ? Math.max(0, usage.limit_bytes - usage.used_bytes) : null),
    onJobFinished: (job) => {
      void refreshUsage();
      if (job.status === 'done' && job.parentId === folderId) void load();
    },
  });

  function handleDrop(e: React.DragEvent, parent: ParentId) {
    if (!canModify) {
      setNotice('You can only upload into your own files.');
      return;
    }
    const list: File[] = [];
    let skippedFolders = 0;
    const items = Array.from(e.dataTransfer.items ?? []);
    if (items.length > 0) {
      // Must be read synchronously, before the event ends.
      for (const it of items) {
        if (it.kind !== 'file') continue;
        const entry = it.webkitGetAsEntry?.();
        if (entry?.isDirectory) {
          skippedFolders++;
          continue;
        }
        const f = it.getAsFile();
        if (f) list.push(f);
      }
    } else {
      list.push(...Array.from(e.dataTransfer.files));
    }
    if (skippedFolders > 0) {
      setNotice(
        `${skippedFolders === 1 ? 'A folder was' : `${skippedFolders} folders were`} skipped: uploading folders is not supported yet. Drop files instead.`,
      );
    }
    uploads.enqueue(list, parent, foreignRoot(parent));
  }

  async function renameItem(item: Item, name: string) {
    if (item.kind === 'folder') await api.renameFolder(item.folder.id, name);
    else await api.renameFile(item.file.id, name);
    await load();
  }
  async function deleteItem(item: Item) {
    if (item.kind === 'folder') await api.deleteFolder(item.folder.id);
    else await api.deleteFile(item.file.id);
    setSelected(null);
    setNotice(`Moved “${nameOf(item)}” to the trash.`);
    await Promise.all([load(), refreshUsage()]);
  }
  async function moveItem(item: Item, dest: ParentId) {
    if (item.kind === 'folder') await api.moveFolder(item.folder.id, dest);
    else await api.moveFile(item.file.id, dest);
    setNotice(`Moved “${nameOf(item)}”.`);
    await load();
  }
  async function copyFile(file: FileItem, dest: ParentId) {
    const res = await api.copyFile(file.id, dest);
    setNotice(`Copied as “${res.file.name}”.`);
    await Promise.all([load(), refreshUsage()]);
  }
  async function copyToMine(file: FileItem) {
    try {
      const res = await api.copyFile(file.id, null);
      setNotice(`Copied to My files as “${res.file.name}”.`);
      await refreshUsage();
    } catch (e) {
      setNotice(e instanceof ApiError ? e.message : 'Could not copy this file.');
    }
  }

  function entriesFor(target: Item | null): MenuEntry[] {
    if (!target) {
      if (!canModify) return [];
      return [
        { label: 'New folder', icon: 'folder-plus', onSelect: () => setDialog({ type: 'newFolder' }) },
        { label: 'Upload files…', icon: 'upload', onSelect: () => fileInput.current?.click() },
      ];
    }
    // Moving is within one person's tree, and the move picker shows yours, so it is offered only for your own items.
    const common: MenuEntry[] = canModify
      ? [
          { label: 'Rename', icon: 'edit', onSelect: () => setDialog({ type: 'rename', item: target }) },
          ...(isMine ? [{ label: 'Move…', icon: 'move' as const, onSelect: () => setDialog({ type: 'move', item: target }) }] : []),
        ]
      : [];
    const trash: MenuEntry[] = canModify
      ? [{ label: 'Move to trash', icon: 'trash', danger: true, separatorBefore: true, onSelect: () => setDialog({ type: 'delete', item: target }) }]
      : [];
    if (target.kind === 'folder') {
      return [{ label: 'Open', icon: 'folder', onSelect: () => router.push(`/files/${target.folder.id}`) }, ...common, ...trash];
    }
    return [
      { label: 'Preview', icon: 'eye', onSelect: () => setDialog({ type: 'preview', file: target.file }) },
      { label: 'Download', icon: 'download', onSelect: () => triggerDownload(target.file) },
      ...(isMine ? [{ label: 'Share…', icon: 'link' as const, onSelect: () => setDialog({ type: 'share', file: target.file }) }] : []),
      { label: 'Version history…', icon: 'history', onSelect: () => setDialog({ type: 'versions', file: target.file }) },
      ...common,
      ...(canModify
        ? [{ label: 'Make a copy…', icon: 'copy' as const, onSelect: () => setDialog({ type: 'copy', file: target.file }) }]
        : [{ label: 'Copy to my files', icon: 'copy' as const, onSelect: () => void copyToMine(target.file) }]),
      ...trash,
    ];
  }

  const openMenuAt = useCallback((x: number, y: number, target: Item | null) => {
    setMenu({ x, y, target });
    if (target) setSelected(key(target));
  }, []);
  const closeMenu = useCallback(() => setMenu(null), []);

  function activate(item: Item) {
    if (item.kind === 'folder') router.push(`/files/${item.folder.id}`);
    else setDialog({ type: 'preview', file: item.file });
  }

  function onItemKeyDown(e: React.KeyboardEvent, item: Item) {
    switch (e.key) {
      case 'Enter':
        e.preventDefault();
        activate(item);
        break;
      case 'F2':
        e.preventDefault();
        if (canModify) setDialog({ type: 'rename', item });
        break;
      case 'Delete':
        e.preventDefault();
        if (canModify) setDialog({ type: 'delete', item });
        break;
      case 'ArrowRight':
      case 'ArrowDown':
      case 'ArrowLeft':
      case 'ArrowUp': {
        e.preventDefault();
        const all = Array.from(document.querySelectorAll<HTMLElement>('[data-item]'));
        const i = all.indexOf(e.currentTarget as HTMLElement);
        const step = e.key === 'ArrowRight' || e.key === 'ArrowDown' ? 1 : -1;
        all[Math.min(all.length - 1, Math.max(0, i + step))]?.focus();
        break;
      }
    }
  }

  function itemProps(item: Item) {
    const k = key(item);
    const isDropTarget = item.kind === 'folder' && dropFolder === item.folder.id;
    return {
      'data-item': '',
      role: 'listitem' as const,
      tabIndex: 0,
      'aria-current': selected === k ? ('true' as const) : undefined,
      className: `${selected === k ? 'selected ' : ''}${isDropTarget ? 'drop-target ' : ''}`,
      onClick: () => setSelected(k),
      onDoubleClick: () => activate(item),
      onKeyDown: (e: React.KeyboardEvent) => onItemKeyDown(e, item),
      onContextMenu: (e: React.MouseEvent) => {
        e.preventDefault();
        e.stopPropagation();
        openMenuAt(e.clientX, e.clientY, item);
      },
      ...(item.kind === 'folder'
        ? {
            onDragOver: (e: React.DragEvent) => {
              if (!hasFiles(e) || !canModify) return; // the container still blocks the browser's default
              e.preventDefault();
              e.stopPropagation();
              e.dataTransfer.dropEffect = 'copy';
              setDropFolder(item.folder.id);
            },
            onDragLeave: () => setDropFolder((cur) => (cur === item.folder.id ? null : cur)),
            onDrop: (e: React.DragEvent) => {
              if (!hasFiles(e) || !canModify) return;
              e.preventDefault();
              e.stopPropagation();
              dragDepth.current = 0;
              setDragging(false);
              setDropFolder(null);
              handleDrop(e, item.folder.id);
            },
          }
        : {}),
    };
  }

  function moreButton(item: Item) {
    return (
      <button
        type="button"
        className="icon-btn icon-btn-sm more-btn"
        aria-label={`Actions for ${nameOf(item)}`}
        aria-haspopup="menu"
        onClick={(e) => {
          e.stopPropagation();
          const r = e.currentTarget.getBoundingClientRect();
          openMenuAt(r.right, r.bottom + 4, item);
        }}
        onDoubleClick={(e) => e.stopPropagation()}
      >
        <Icon name="dots" size={18} />
      </button>
    );
  }

  const items: Item[] = data
    ? [
        ...data.folders.map((folder): Item => ({ kind: 'folder', folder })),
        ...data.files.map((file): Item => ({ kind: 'file', file })),
      ]
    : [];

  if (loadError) {
    const gone = loadError.status === 404;
    return (
      <section className="panel" role="alert">
        <h2>{gone ? 'Folder not found' : 'Could not load files'}</h2>
        <p className="muted">
          {gone ? 'This folder does not exist or was deleted.' : loadError.message}
        </p>
        <div className="row">
          {gone ? (
            <Link className="btn btn-primary" href="/files">
              Go to My files
            </Link>
          ) : (
            <button type="button" className="btn btn-primary" onClick={() => void load()}>
              Try again
            </button>
          )}
        </div>
      </section>
    );
  }

  const here = data?.folder ?? null;
  const dialogParent: ParentId = here?.id ?? null;

  return (
    <div
      className={`explorer${dragging ? ' dragging' : ''}`}
      onDragEnter={(e) => {
        if (!hasFiles(e)) return;
        e.preventDefault();
        if (!canModify) return;
        dragDepth.current++;
        setDragging(true);
      }}
      onDragOver={(e) => {
        if (!hasFiles(e)) return;
        e.preventDefault(); // never let the browser open a dropped file
        e.dataTransfer.dropEffect = canModify ? 'copy' : 'none';
      }}
      onDragLeave={(e) => {
        if (!hasFiles(e)) return;
        dragDepth.current = Math.max(0, dragDepth.current - 1);
        if (dragDepth.current === 0) setDragging(false);
      }}
      onDrop={(e) => {
        if (!hasFiles(e)) return;
        e.preventDefault();
        dragDepth.current = 0;
        setDragging(false);
        handleDrop(e, folderId);
      }}
    >
      {folderId === null && <PeopleBar currentOwnerId={space?.id} />}
      {data && !isMine && (
        <p className="notice" role="note">
          {canModify
            ? `Administrator access: changes you make here affect ${space?.display_name}’s files and are recorded in the activity log.`
            : `You are viewing ${space?.display_name}’s files. You can preview, download, and copy them to My files, but only ${space?.display_name} can change them.`}
        </p>
      )}
      <header className="explorer-head">
        <nav className="crumbs" aria-label="Folder path">
          {data && data.breadcrumbs.length > 0 ? (
            <Link href={rootHref} className="crumb">
              {isMine ? 'My files' : `${space?.display_name}’s files`}
            </Link>
          ) : (
            <h1 className="crumb-current">{isMine ? 'My files' : `${space?.display_name ?? 'Shared'}’s files`}</h1>
          )}
          {data?.breadcrumbs.map((c, i) => {
            const last = i === data.breadcrumbs.length - 1;
            return (
              <span className="crumb-wrap" key={c.id}>
                <Icon name="chevron" size={14} />
                {last ? (
                  <h1 className="crumb-current" aria-current="page">
                    {c.name}
                  </h1>
                ) : (
                  <Link href={`/files/${c.id}`} className="crumb">
                    {c.name}
                  </Link>
                )}
              </span>
            );
          })}
        </nav>

        <div className="toolbar">
          {(isMine || folderId !== null) && <SearchBox folderId={folderId} />}
          {canModify && (
            <>
              <button type="button" className="btn btn-quiet btn-with-icon" onClick={() => setDialog({ type: 'newFolder' })}>
                <Icon name="folder-plus" size={18} />
                <span>New folder</span>
              </button>
              <button type="button" className="btn btn-primary btn-with-icon" onClick={() => fileInput.current?.click()}>
                <Icon name="upload" size={18} />
                <span>Upload</span>
              </button>
            </>
          )}
          <div className="segmented" role="group" aria-label="View">
            <button type="button" aria-pressed={view === 'grid'} aria-label="Grid view" title="Grid view" onClick={() => chooseView('grid')}>
              <Icon name="tiles" size={18} />
            </button>
            <button type="button" aria-pressed={view === 'list'} aria-label="List view" title="List view" onClick={() => chooseView('list')}>
              <Icon name="list" size={18} />
            </button>
          </div>
          <input
            ref={fileInput}
            type="file"
            multiple
            hidden
            data-testid="file-input"
            onChange={(e) => {
              uploads.enqueue(Array.from(e.target.files ?? []), folderId, foreignRoot(folderId));
              e.target.value = '';
            }}
          />
        </div>
      </header>

      <div
        className="explorer-body"
        onContextMenu={(e) => {
          e.preventDefault();
          if (canModify) openMenuAt(e.clientX, e.clientY, null);
        }}
        onClick={(e) => e.target === e.currentTarget && setSelected(null)}
      >
        {data === null ? (
          <p className="muted explorer-note" role="status">
            Loading…
          </p>
        ) : items.length === 0 ? (
          <div className="explorer-empty">
            <Icon name="upload" size={34} />
            <strong>This folder is empty</strong>
            <span className="muted">{canModify ? 'Drag files here, or use Upload.' : 'There is nothing here yet.'}</span>
          </div>
        ) : view === 'grid' ? (
          <div className="file-grid" role="list" aria-label="Files and folders" onClick={(e) => e.target === e.currentTarget && setSelected(null)}>
            {items.map((item) => (
              <div key={key(item)} {...itemProps(item)} className={`${itemProps(item).className}file-card`}>
                <div className="card-top">
                  <Icon
                    name={item.kind === 'folder' ? 'folder' : iconFor(item.file.mime_type, item.file.name)}
                    size={34}
                    className={item.kind === 'folder' ? 'icon-folder' : 'icon-file'}
                  />
                  {moreButton(item)}
                </div>
                <span className="card-name" title={nameOf(item)}>
                  {nameOf(item)}
                </span>
                <span className="card-meta muted">
                  {item.kind === 'file' ? `${formatBytes(item.file.size_bytes)} · ${formatModified(item.file.updated_at)}` : formatModified(item.folder.updated_at)}
                </span>
              </div>
            ))}
          </div>
        ) : (
          <div className="file-list" role="list" aria-label="Files and folders" onClick={(e) => e.target === e.currentTarget && setSelected(null)}>
            <div className="list-head" aria-hidden="true">
              <span>Name</span>
              <span>Size</span>
              <span>Modified</span>
              <span />
            </div>
            {items.map((item) => (
              <div key={key(item)} {...itemProps(item)} className={`${itemProps(item).className}file-row`}>
                <span className="row-name">
                  <Icon
                    name={item.kind === 'folder' ? 'folder' : iconFor(item.file.mime_type, item.file.name)}
                    size={20}
                    className={item.kind === 'folder' ? 'icon-folder' : 'icon-file'}
                  />
                  <span className="row-name-text" title={nameOf(item)}>
                    {nameOf(item)}
                  </span>
                </span>
                <span className="row-size muted">{item.kind === 'file' ? formatBytes(item.file.size_bytes) : '—'}</span>
                <span className="row-date muted">{formatModified(item.kind === 'file' ? item.file.updated_at : item.folder.updated_at)}</span>
                {moreButton(item)}
              </div>
            ))}
          </div>
        )}
      </div>

      {dragging && (
        <div className="drop-overlay" aria-hidden="true">
          <Icon name="upload" size={40} />
          <strong>Drop files to upload{here ? ` to “${here.name}”` : ''}</strong>
        </div>
      )}

      {notice && (
        <div className="toast" role="status">
          {notice}
          <button type="button" className="icon-btn icon-btn-sm" aria-label="Dismiss" onClick={() => setNotice(null)}>
            <Icon name="close" size={16} />
          </button>
        </div>
      )}

      <UploadPanel jobs={uploads.jobs} active={uploads.active} onCancel={uploads.cancel} onClear={uploads.clearFinished} />

      {menu && (
        <ContextMenu
          x={menu.x}
          y={menu.y}
          label={menu.target ? `Actions for ${nameOf(menu.target)}` : 'Folder actions'}
          entries={entriesFor(menu.target)}
          onClose={closeMenu}
        />
      )}

      {dialog?.type === 'newFolder' && (
        <NameDialog
          title="New folder"
          label="Folder name"
          confirmLabel="Create"
          onSubmit={async (name) => {
            await api.createFolder(name, dialogParent, foreignRoot(dialogParent));
            await load();
          }}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.type === 'rename' && (
        <NameDialog
          title={`Rename ${dialog.item.kind === 'folder' ? 'folder' : 'file'}`}
          label="New name"
          initial={nameOf(dialog.item)}
          selectStem={dialog.item.kind === 'file'}
          confirmLabel="Rename"
          onSubmit={(name) => renameItem(dialog.item, name)}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.type === 'delete' && (
        <ConfirmDialog
          title={`Move ${dialog.item.kind === 'folder' ? 'folder' : 'file'} to trash?`}
          message={
            dialog.item.kind === 'folder' ? (
              <>“{nameOf(dialog.item)}” and everything inside it will be moved to the trash. You can restore it from Trash until it is emptied or expires.</>
            ) : (
              <>“{nameOf(dialog.item)}” will be moved to the trash. You can restore it from Trash until it is emptied or expires.</>
            )
          }
          confirmLabel="Move to trash"
          busyLabel="Moving…"
          onConfirm={() => deleteItem(dialog.item)}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.type === 'move' && (
        <FolderPicker
          title={`Move “${nameOf(dialog.item)}”`}
          confirmLabel="Move here"
          excludeFolderId={dialog.item.kind === 'folder' ? dialog.item.folder.id : undefined}
          currentParentId={dialogParent}
          disallowSameParent
          onPick={(dest) => moveItem(dialog.item, dest)}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.type === 'copy' && (
        <FolderPicker
          title={`Copy “${dialog.file.name}”`}
          confirmLabel="Copy here"
          currentParentId={dialogParent}
          disallowSameParent={false}
          onPick={(dest) => copyFile(dialog.file, dest)}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.type === 'preview' && (
        <PreviewModal
          file={dialog.file}
          onClose={() => setDialog(null)}
          onShare={(f) => setDialog({ type: 'share', file: f })}
          onVersions={(f) => setDialog({ type: 'versions', file: f })}
        />
      )}
      {dialog?.type === 'share' && <ShareDialog fileId={dialog.file.id} fileName={dialog.file.name} onClose={() => setDialog(null)} />}
      {dialog?.type === 'versions' && (
        <VersionHistoryDialog
          file={dialog.file}
          onClose={() => setDialog(null)}
          onChanged={() => void Promise.all([load(), refreshUsage()])}
        />
      )}
    </div>
  );
}
