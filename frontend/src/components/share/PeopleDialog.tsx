'use client';

import { useEffect, useState } from 'react';
import { Modal, errorText } from '@/components/files/Dialogs';
import { api, type Person, type Sharee } from '@/lib/api';
import { candidates } from '@/lib/sharing';

// Choose people (from the registered users) to give access to.
export function PeopleDialog({
  title,
  confirmLabel,
  already,
  onConfirm,
  onClose,
}: {
  title: string;
  confirmLabel: string;
  already: Array<Pick<Sharee, 'id'>>;
  onConfirm: (userIds: string[]) => Promise<void>;
  onClose: () => void;
}) {
  const [people, setPeople] = useState<Person[] | null>(null);
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api
      .shareUsers()
      .then((r) => setPeople(candidates(r.users, already)))
      .catch((e) => setError(errorText(e)));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  function toggle(id: string) {
    setPicked((p) => {
      const n = new Set(p);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });
  }

  async function submit() {
    setBusy(true);
    setError(null);
    try {
      await onConfirm([...picked]);
      onClose();
    } catch (e) {
      setError(errorText(e));
      setBusy(false);
    }
  }

  return (
    <Modal title={title} onClose={onClose}>
      <div className="modal-body">
        {people === null && !error && <p className="muted">Loading…</p>}
        {people?.length === 0 && <p className="muted">Everybody already has this access.</p>}
        <div className="picker-list" role="group" aria-label="People">
          {people?.map((p) => (
            <label key={p.id} className="picker-row">
              <input type="checkbox" checked={picked.has(p.id)} onChange={() => toggle(p.id)} />
              <span>{p.display_name}</span>
            </label>
          ))}
        </div>
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}
        <div className="modal-actions">
          <button type="button" className="btn btn-quiet" onClick={onClose}>
            Cancel
          </button>
          <button type="button" className="btn btn-primary" onClick={() => void submit()} disabled={busy || picked.size === 0}>
            {busy ? 'Working…' : confirmLabel}
          </button>
        </div>
      </div>
    </Modal>
  );
}
