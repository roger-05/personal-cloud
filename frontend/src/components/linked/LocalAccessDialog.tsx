'use client';

import { useEffect, useState } from 'react';
import { api, type LocalLink, type Person } from '@/lib/api';
import { Modal, errorText } from '@/components/files/Dialogs';

export function LocalAccessDialog({
  link,
  onSaved,
  onClose,
}: {
  link: LocalLink;
  onSaved: () => Promise<void>;
  onClose: () => void;
}) {
  const [people, setPeople] = useState<Person[] | null>(null);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    let cancelled = false;
    Promise.all([api.shareUsers(), api.localLinkShares(link.id)]).then(([directory, grants]) => {
      if (!cancelled) {
        setPeople(directory.users);
        setSelected(new Set(grants.users.map((person) => person.id)));
      }
    }).catch((e) => {
      if (!cancelled) setError(errorText(e));
    });
    return () => {
      cancelled = true;
    };
  }, [link.id]);

  async function save() {
    setBusy(true);
    setError(null);
    try {
      await api.updateLocalLinkShares(link.id, [...selected]);
      await onSaved();
      onClose();
    } catch (e) {
      setError(errorText(e));
      setBusy(false);
    }
  }

  return (
    <Modal title={`Access · ${link.path}`} onClose={onClose}>
      <div className="modal-body">
        <p className="muted">Only you can access this link unless you select people below. You can change access at any time.</p>
        {people === null && !error && <p className="muted" role="status">Loading…</p>}
        {people?.length === 0 && <p className="muted">There are no other active users to share with.</p>}
        <div className="picker-list" role="group" aria-label="People with access">
          {people?.map((person) => (
            <label key={person.id} className="picker-row">
              <input
                type="checkbox"
                checked={selected.has(person.id)}
                onChange={() => setSelected((current) => {
                  const next = new Set(current);
                  if (next.has(person.id)) next.delete(person.id);
                  else next.add(person.id);
                  return next;
                })}
              />
              <span>{person.display_name}</span>
            </label>
          ))}
        </div>
        {error && <p className="field-error" role="alert">{error}</p>}
        <div className="modal-actions">
          <button type="button" className="btn btn-quiet" onClick={onClose}>Cancel</button>
          <button type="button" className="btn btn-primary" onClick={() => void save()} disabled={busy || people === null}>
            {busy ? 'Saving…' : 'Save access'}
          </button>
        </div>
      </div>
    </Modal>
  );
}
