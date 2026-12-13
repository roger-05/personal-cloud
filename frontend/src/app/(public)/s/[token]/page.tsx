'use client';

import { use, useCallback, useEffect, useState, type FormEvent } from 'react';
import { Icon } from '@/components/Icon';
import { PreviewBody } from '@/components/files/PreviewBody';
import { api, ApiError, publicBase, type PublicShare } from '@/lib/api';
import { iconFor } from '@/lib/fileKinds';
import { formatBytes, formatRelative } from '@/lib/format';

type View =
  | { s: 'loading' }
  | { s: 'gone'; title: string; text: string }
  | { s: 'error'; text: string }
  | { s: 'ready'; share: PublicShare };

export default function PublicSharePage({ params }: { params: Promise<{ token: string }> }) {
  const { token } = use(params);
  const [view, setView] = useState<View>({ s: 'loading' });

  const load = useCallback(async () => {
    try {
      setView({ s: 'ready', share: await api.publicShare(token) });
    } catch (e) {
      if (e instanceof ApiError && e.status === 410) {
        setView({
          s: 'gone',
          title: e.code === 'share_revoked' ? 'This link was revoked' : 'This link has expired',
          text: 'Ask the person who shared it with you for a new link.',
        });
      } else if (e instanceof ApiError && e.status === 404) {
        setView({
          s: 'gone',
          title: 'This link is not available',
          text: 'It may be mistyped, or the file may have been removed.',
        });
      } else {
        setView({ s: 'error', text: e instanceof ApiError ? e.message : 'Something went wrong.' });
      }
    }
  }, [token]);

  useEffect(() => {
    void load();
  }, [load]);

  if (view.s === 'loading') {
    return (
      <p className="muted" role="status">
        Loading…
      </p>
    );
  }
  if (view.s === 'gone' || view.s === 'error') {
    return (
      <section className="panel public-card center" role="alert">
        <Icon name="alert" size={36} />
        <h1>{view.s === 'gone' ? view.title : 'Could not open this link'}</h1>
        <p className="muted">{view.s === 'gone' ? view.text : view.text}</p>
        {view.s === 'error' && (
          <button type="button" className="btn btn-primary" onClick={() => void load()}>
            Try again
          </button>
        )}
      </section>
    );
  }

  const { share } = view;
  if (share.requires_password && !share.unlocked) {
    return <PasswordGate token={token} onUnlocked={() => void load()} />;
  }
  const file = share.file!;
  const base = publicBase(token);

  return (
    <section className="panel public-card">
      <div className="public-file-head">
        <Icon name={iconFor(file.mime_type, file.name)} size={34} className="icon-file" />
        <div className="public-file-text">
          <h1 title={file.name}>{file.name}</h1>
          <p className="muted">
            {formatBytes(file.size_bytes)}
            {share.expires_at ? ` · link expires ${formatRelative(share.expires_at)}` : ''}
          </p>
        </div>
        {share.allow_download ? (
          <a className="btn btn-primary btn-with-icon" href={`${base}/content`} download={file.name}>
            <Icon name="download" size={16} />
            <span>Download</span>
          </a>
        ) : (
          <span className="badge" title="The owner has turned downloads off for this link">
            View only
          </span>
        )}
      </div>
      <div className="preview-stage">
        <PreviewBody name={file.name} inlineSrc={`${base}/inline`} load={() => api.publicPreview(token).then((r) => r.preview)} />
      </div>
      {!share.allow_download && (
        <p className="muted preview-note">
          Downloads are turned off for this link. What your browser displays can still be saved by other means; view-only is a courtesy, not copy protection.
        </p>
      )}
    </section>
  );
}

function PasswordGate({ token, onUnlocked }: { token: string; onUnlocked: () => void }) {
  const [password, setPassword] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await api.unlockShare(token, password);
      onUnlocked();
    } catch (err) {
      if (err instanceof ApiError && err.status === 429) setError('Too many wrong passwords. Please wait a few minutes before trying again.');
      else if (err instanceof ApiError && err.status === 403) setError('That password is not correct.');
      else setError(err instanceof ApiError ? err.message : 'Something went wrong.');
      setBusy(false);
      setPassword('');
    }
  }

  return (
    <section className="panel public-card center">
      <Icon name="lock" size={36} />
      <h1>This file is password protected</h1>
      <p className="muted">Enter the password you were given to view it.</p>
      <form className="public-gate" onSubmit={(e) => void submit(e)}>
        <label className="sr-only" htmlFor="share-password">
          Password
        </label>
        <input
          id="share-password"
          type="password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          autoComplete="off"
          autoFocus
          required
          maxLength={128}
          aria-invalid={error ? true : undefined}
          aria-describedby={error ? 'share-pw-error' : undefined}
        />
        <button type="submit" className="btn btn-primary" disabled={busy || !password}>
          {busy ? 'Checking…' : 'Unlock'}
        </button>
      </form>
      {error && (
        <p id="share-pw-error" className="field-error" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}
