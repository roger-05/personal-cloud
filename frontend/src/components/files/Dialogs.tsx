'use client';

import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { Icon } from '@/components/Icon';
import { api, ApiError, type Crumb, type FolderItem, type ParentId } from '@/lib/api';

export function Modal({
  title,
  onClose,
  children,
  wide = false,
}: {
  title: string;
  onClose: () => void;
  children: ReactNode;
  wide?: boolean;
}) {
  const titleId = useId();
  const ref = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const previouslyFocused = document.activeElement as HTMLElement | null;
    const first = ref.current?.querySelector<HTMLElement>('[data-autofocus], input, button');
    first?.focus();
    return () => previouslyFocused?.focus?.();
  }, []);

  function onKeyDown(e: React.KeyboardEvent) {
    if (e.key === 'Escape') {
      e.stopPropagation();
      onClose();
      return;
    }
    if (e.key !== 'Tab') return;
    const focusable = Array.from(
      ref.current?.querySelectorAll<HTMLElement>('button:not(:disabled), input:not(:disabled), [tabindex="0"]') ?? [],
    );
    if (focusable.length === 0) return;
    const first = focusable[0];
    const last = focusable[focusable.length - 1];
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first.focus();
    }
  }

  return (
    <div className="modal-backdrop" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div ref={ref} className={`modal${wide ? ' modal-wide' : ''}`} role="dialog" aria-modal="true" aria-labelledby={titleId} onKeyDown={onKeyDown}>
        <div className="modal-head">
          <h2 id={titleId}>{title}</h2>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="Close">
            <Icon name="close" />
          </button>
        </div>
        {children}
      </div>
    </div>
  );
}

export function errorText(e: unknown): string {
  if (e instanceof ApiError) return Object.values(e.details)[0] ?? e.message;
  return 'Something went wrong. Please try again.';
}

export function NameDialog({
  title,
  label,
  initial = '',
  confirmLabel,
  selectStem = false,
  onSubmit,
  onClose,
}: {
  title: string;
  label: string;
  initial?: string;
  confirmLabel: string;
  selectStem?: boolean; // preselect the name without its extension
  onSubmit: (name: string) => Promise<void>;
  onClose: () => void;
}) {
  const [name, setName] = useState(initial);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  const inputId = useId();

  useEffect(() => {
    const el = input.current;
    if (!el) return;
    el.focus();
    const dot = initial.lastIndexOf('.');
    el.setSelectionRange(0, selectStem && dot > 0 ? dot : initial.length);
  }, [initial, selectStem]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    const trimmed = name.trim();
    if (!trimmed) {
      setError('Enter a name.');
      return;
    }
    if (trimmed === initial) {
      onClose();
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await onSubmit(trimmed);
      onClose();
    } catch (err) {
      setError(errorText(err));
      setBusy(false);
    }
  }

  return (
    <Modal title={title} onClose={onClose}>
      <form onSubmit={submit} className="modal-body" noValidate>
        <label htmlFor={inputId} className="modal-label">
          {label}
        </label>
        <input
          id={inputId}
          ref={input}
          className="modal-input"
          value={name}
          maxLength={255}
          autoComplete="off"
          spellCheck={false}
          aria-invalid={error ? true : undefined}
          aria-describedby={error ? `${inputId}-err` : undefined}
          onChange={(e) => setName(e.target.value)}
        />
        {error && (
          <p id={`${inputId}-err`} className="field-error" role="alert">
            {error}
          </p>
        )}
        <div className="modal-actions">
          <button type="button" className="btn btn-quiet" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy ? 'Working…' : confirmLabel}
          </button>
        </div>
      </form>
    </Modal>
  );
}

export function ConfirmDialog({
  title,
  message,
  confirmLabel,
  busyLabel = 'Working…',
  danger = true,
  onConfirm,
  onClose,
}: {
  title: string;
  message: ReactNode;
  confirmLabel: string;
  busyLabel?: string;
  danger?: boolean;
  onConfirm: () => Promise<void>;
  onClose: () => void;
}) {
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function confirm() {
    setBusy(true);
    setError(null);
    try {
      await onConfirm();
      onClose();
    } catch (err) {
      setError(errorText(err));
      setBusy(false);
    }
  }

  return (
    <Modal title={title} onClose={onClose}>
      <div className="modal-body">
        <p>{message}</p>
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}
        <div className="modal-actions">
          <button type="button" className="btn btn-quiet" onClick={onClose} data-autofocus>
            Cancel
          </button>
          <button type="button" className={`btn ${danger ? 'btn-danger' : 'btn-primary'}`} onClick={() => void confirm()} disabled={busy}>
            {busy ? busyLabel : confirmLabel}
          </button>
        </div>
      </div>
    </Modal>
  );
}

// Pick a destination folder for move/copy.
export function FolderPicker({
  title,
  confirmLabel,
  excludeFolderId,
  currentParentId,
  disallowSameParent,
  requireFolder = false,
  onPick,
  onClose,
}: {
  title: string;
  confirmLabel: string;
  excludeFolderId?: string;
  currentParentId: ParentId;
  disallowSameParent: boolean;
  /** The top level is not a valid choice: open a folder first. */
  requireFolder?: boolean;
  onPick: (destination: ParentId) => Promise<void>;
  onClose: () => void;
}) {
  const [at, setAt] = useState<ParentId>(currentParentId);
  const [crumbs, setCrumbs] = useState<Crumb[]>([]);
  const [folders, setFolders] = useState<FolderItem[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    let cancelled = false;
    setFolders(null);
    api
      .listFolder(at)
      .then((c) => {
        if (cancelled) return;
        setCrumbs(c.breadcrumbs);
        setFolders(c.folders.filter((f) => f.id !== excludeFolderId));
      })
      .catch((e) => {
        if (!cancelled) setError(errorText(e));
      });
    return () => {
      cancelled = true;
    };
  }, [at, excludeFolderId]);

  const needsFolder = requireFolder && at === null;
  const sameParent = (disallowSameParent && at === currentParentId) || needsFolder;

  async function pick() {
    setBusy(true);
    setError(null);
    try {
      await onPick(at);
      onClose();
    } catch (err) {
      setError(errorText(err));
      setBusy(false);
    }
  }

  return (
    <Modal title={title} onClose={onClose}>
      <div className="modal-body">
        <nav className="picker-crumbs" aria-label="Destination path">
          <button type="button" className="crumb" onClick={() => setAt(null)}>
            My files
          </button>
          {crumbs.map((c) => (
            <span key={c.id} className="crumb-wrap">
              <Icon name="chevron" size={14} />
              <button type="button" className="crumb" onClick={() => setAt(c.id)}>
                {c.name}
              </button>
            </span>
          ))}
        </nav>
        <div className="picker-list" role="listbox" aria-label="Folders">
          {folders === null && !error && <p className="muted picker-note">Loading…</p>}
          {folders?.length === 0 && <p className="muted picker-note">No subfolders here.</p>}
          {folders?.map((f) => (
            <button key={f.id} type="button" role="option" aria-selected="false" className="picker-row" onClick={() => setAt(f.id)}>
              <Icon name="folder" size={18} />
              <span>{f.name}</span>
              <Icon name="chevron" size={14} />
            </button>
          ))}
        </div>
        {needsFolder ? (
          <p className="muted picker-note">Open the folder you want to choose.</p>
        ) : (
          sameParent && <p className="muted picker-note">This is where it already is. Choose another folder.</p>
        )}
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}
        <div className="modal-actions">
          <button type="button" className="btn btn-quiet" onClick={onClose}>
            Cancel
          </button>
          <button type="button" className="btn btn-primary" onClick={() => void pick()} disabled={busy || sameParent}>
            {busy ? 'Working…' : confirmLabel}
          </button>
        </div>
      </div>
    </Modal>
  );
}
