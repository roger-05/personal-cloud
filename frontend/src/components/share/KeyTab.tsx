'use client';

import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { CopyButton } from '@/components/CopyButton';
import { ConfirmDialog, errorText } from '@/components/files/Dialogs';
import { api, type SharingKey } from '@/lib/api';
import { formatDateTime } from '@/lib/format';
import { maskKey } from '@/lib/sharing';

export function KeyTab() {
  const [key, setKey] = useState<SharingKey | null | undefined>(undefined);
  const [show, setShow] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [entered, setEntered] = useState('');
  const [redeemMsg, setRedeemMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      setKey((await api.sharingKey()).key);
      setError(null);
    } catch (e) {
      setError(errorText(e));
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);

  async function generate() {
    const r = await api.regenerateSharingKey();
    setKey(r.key);
    setShow(true);
  }

  async function redeem(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setRedeemMsg(null);
    try {
      const r = await api.redeemSharingKey(entered.trim());
      setRedeemMsg({ ok: true, text: `You can now open all of ${r.owner.display_name}’s folders. Find them under “Shared with me”.` });
      setEntered('');
    } catch (err) {
      setRedeemMsg({ ok: false, text: errorText(err) });
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <section className="panel" aria-label="My sharing key">
        <h2>My sharing key</h2>
        <p className="muted">
          Anyone you give this key to can open <strong>all</strong> of your folders, read-only, until you generate a new key. Keys are created by the system; you cannot choose
          or edit one. For access to a single folder, share that folder instead.
        </p>
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}
        {key === undefined && !error && <p className="muted">Loading…</p>}
        {key === null && <p className="empty">You have not generated a key yet.</p>}
        {key && (
          <>
            <p className="share-url">
              <code aria-label="Your sharing key">{show ? key.key : maskKey(key.key)}</code>
            </p>
            <p className="muted">Generated {formatDateTime(key.generated_at)}</p>
            <div className="share-actions">
              <button type="button" className="btn btn-quiet" onClick={() => setShow((s) => !s)} aria-pressed={show}>
                {show ? 'Hide' : 'Show'}
              </button>
              <CopyButton text={key.key} label="Copy key" />
            </div>
          </>
        )}
        <div className="share-actions">
          <button type="button" className="btn btn-primary" onClick={() => (key ? setConfirm(true) : void generate())}>
            {key ? 'Generate new key' : 'Generate key'}
          </button>
        </div>
      </section>

      <section className="panel" aria-label="Use someone's key">
        <h2>Use someone else’s key</h2>
        <p className="muted">Paste a key somebody gave you to open all of their folders.</p>
        <form className="search-form" onSubmit={(e) => void redeem(e)}>
          <input
            className="modal-input"
            value={entered}
            onChange={(e) => setEntered(e.target.value)}
            placeholder="pck_…"
            autoComplete="off"
            spellCheck={false}
            aria-label="Sharing key"
          />
          <button type="submit" className="btn btn-primary" disabled={busy || entered.trim() === ''}>
            {busy ? 'Checking…' : 'Use key'}
          </button>
        </form>
        {redeemMsg && (
          <p className={redeemMsg.ok ? 'muted' : 'field-error'} role={redeemMsg.ok ? 'status' : 'alert'}>
            {redeemMsg.text}
          </p>
        )}
      </section>

      {confirm && (
        <ConfirmDialog
          title="Generate a new key?"
          message="The old key stops working immediately, and everybody who used it loses the access it gave them. People you shared specific folders with keep their access."
          confirmLabel="Generate new key"
          busyLabel="Generating…"
          onConfirm={generate}
          onClose={() => setConfirm(false)}
        />
      )}
    </>
  );
}
