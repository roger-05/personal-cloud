'use client';

import { useEffect, useState, type FormEvent } from 'react';
import Link from 'next/link';
import { Field } from '@/components/Field';
import { api, ApiError } from '@/lib/api';
import { useAuth } from '@/lib/auth';

const MIN_PASSWORD = 10;

export default function RegisterPage() {
  const { register } = useAuth();
  const [setup, setSetup] = useState<{ needs_setup: boolean; registration_open: boolean } | null>(null);
  const [name, setName] = useState('');
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [error, setError] = useState('');
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api.setup().then(setSetup).catch(() => {});
  }, []);

  async function onSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setError('');

    const local: Record<string, string> = {};
    if (password.length < MIN_PASSWORD) local.password = `Use at least ${MIN_PASSWORD} characters`;
    if (confirm !== password) local.confirm = 'Passwords do not match';
    if (Object.keys(local).length > 0) {
      setFieldErrors(local);
      return;
    }

    setFieldErrors({});
    setBusy(true);
    try {
      await register({ email, display_name: name, password });
    } catch (err) {
      if (err instanceof ApiError) {
        setError(err.code === 'validation_failed' ? '' : err.message);
        setFieldErrors(err.details);
      } else {
        setError('Something went wrong. Please try again.');
      }
      setBusy(false);
    }
  }

  if (setup && !setup.needs_setup && !setup.registration_open) {
    return (
      <div className="auth-card">
        <h1>Sign-up is closed</h1>
        <p className="muted">Ask the administrator to create an account for you.</p>
        <p className="auth-switch">
          <Link href="/login">Back to sign in</Link>
        </p>
      </div>
    );
  }
  const first = setup?.needs_setup ?? false;

  return (
    <form className="auth-card" onSubmit={onSubmit} noValidate>
      <h1>{first ? 'Set up your cloud' : 'Create your account'}</h1>
      {first && <p className="muted">Create the administrator account. You can add other people afterwards from the Admin page.</p>}

      <div role="alert" aria-live="polite">
        {error && <p className="form-error">{error}</p>}
      </div>

      <Field
        label="Name"
        name="display_name"
        autoComplete="name"
        required
        value={name}
        onChange={(e) => setName(e.target.value)}
        error={fieldErrors.display_name}
      />
      <Field
        label="Email"
        name="email"
        type="email"
        autoComplete="email"
        required
        value={email}
        onChange={(e) => setEmail(e.target.value)}
        error={fieldErrors.email}
      />
      <Field
        label="Password"
        name="password"
        type="password"
        autoComplete="new-password"
        required
        value={password}
        onChange={(e) => setPassword(e.target.value)}
        error={fieldErrors.password}
        hint={`At least ${MIN_PASSWORD} characters.`}
      />
      <Field
        label="Confirm password"
        name="confirm"
        type="password"
        autoComplete="new-password"
        required
        value={confirm}
        onChange={(e) => setConfirm(e.target.value)}
        error={fieldErrors.confirm}
      />

      <button type="submit" className="btn btn-primary" disabled={busy}>
        {busy ? 'Creating account…' : first ? 'Create administrator' : 'Create account'}
      </button>

      {!first && (
        <p className="auth-switch">
          Already have an account? <Link href="/login">Sign in</Link>
        </p>
      )}
    </form>
  );
}
