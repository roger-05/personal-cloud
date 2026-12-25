'use client';

import { useEffect, useState, type FormEvent } from 'react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { Field } from '@/components/Field';
import { api, ApiError } from '@/lib/api';
import { useAuth } from '@/lib/auth';

export default function LoginPage() {
  const { login, resetPassword } = useAuth();
  const router = useRouter();
  const [canRegister, setCanRegister] = useState(false);
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [error, setError] = useState('');
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [mode, setMode] = useState<'signin' | 'forgot' | 'reset'>('signin');
  const [newPassword, setNewPassword] = useState('');
  const [notice, setNotice] = useState('');

  useEffect(() => {
    api
      .setup()
      .then((s) => (s.needs_setup ? router.replace('/register') : setCanRegister(s.registration_open)))
      .catch(() => {});
  }, [router]);

  async function onSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    setError('');
    setFieldErrors({});
    setNotice('');
    try {
      if (mode === 'forgot') {
        await api.requestPasswordReset(email);
        setNotice('Request sent. Contact your administrator for a temporary password, then sign in with it here.');
        setMode('signin');
        setBusy(false);
      } else if (mode === 'reset') {
        await resetPassword({ email, temporary_password: password, new_password: newPassword });
      } else {
        await login(email, password);
      }
    } catch (err) {
      if (err instanceof ApiError && err.code === 'password_change_required') {
        setMode('reset');
      } else if (err instanceof ApiError) {
        setError(err.code === 'validation_failed' ? '' : err.message);
        setFieldErrors(err.details);
      } else {
        setError('Something went wrong. Please try again.');
      }
    }
    setBusy(false);
  }

  function switchTo(next: 'signin' | 'forgot') {
    setMode(next);
    setPassword('');
    setNewPassword('');
    setError('');
    setNotice('');
    setFieldErrors({});
  }

  return (
    <form className="auth-card" onSubmit={onSubmit} noValidate>
      <h1>{mode === 'signin' ? 'Sign in' : mode === 'forgot' ? 'Forgot password' : 'Choose a new password'}</h1>
      <p className="muted">
        {mode === 'signin'
          ? 'Welcome back. Enter your details to open your cloud.'
          : mode === 'forgot'
            ? 'Your administrator will be asked for a temporary password.'
            : 'Your temporary password was accepted. Set your own to continue.'}
      </p>

      <div role="alert" aria-live="polite">
        {error && <p className="form-error">{error}</p>}
      </div>
      {notice && <p className="notice" role="status">{notice}</p>}

      {mode !== 'reset' && (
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
      )}
      {mode === 'signin' && (
        <Field
          label="Password"
          name="password"
          type="password"
          autoComplete="current-password"
          required
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          error={fieldErrors.password}
        />
      )}
      {mode === 'reset' && (
        <Field
          label="New password"
          name="new_password"
          type="password"
          autoComplete="new-password"
          required
          value={newPassword}
          onChange={(e) => setNewPassword(e.target.value)}
          error={fieldErrors.new_password}
        />
      )}

      <button type="submit" className="btn btn-primary" disabled={busy}>
        {busy ? 'Please wait…' : mode === 'signin' ? 'Sign in' : mode === 'forgot' ? 'Send request' : 'Set password'}
      </button>

      <p className="auth-switch">
        <button type="button" className="btn btn-quiet" onClick={() => switchTo(mode === 'signin' ? 'forgot' : 'signin')}>
          {mode === 'signin' ? 'Forgot password?' : 'Back to sign in'}
        </button>
      </p>

      {canRegister && mode === 'signin' && (
        <p className="auth-switch">
          New here? <Link href="/register">Create an account</Link>
        </p>
      )}
    </form>
  );
}
