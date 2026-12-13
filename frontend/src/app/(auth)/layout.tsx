'use client';

import { useEffect, type ReactNode } from 'react';
import { useRouter } from 'next/navigation';
import { Icon } from '@/components/Icon';
import { ThemeToggle } from '@/components/ThemeToggle';
import { useAuth } from '@/lib/auth';

export default function AuthLayout({ children }: { children: ReactNode }) {
  const { state } = useAuth();
  const router = useRouter();

  useEffect(() => {
    if (state.status === 'authenticated') router.replace('/');
  }, [state.status, router]);

  return (
    <main className="auth-page">
      <section className="auth-brand" aria-hidden="true">
        <Icon name="cloud" size={44} />
        <p className="auth-wordmark">Personal Cloud</p>
        <p className="auth-tagline">Your files, on hardware you own.</p>
        <Icon name="cloud" size={420} className="auth-watermark" />
      </section>

      <section className="auth-form-wrap">
        <div className="auth-theme">
          <ThemeToggle />
        </div>
        {state.status === 'loading' || state.status === 'authenticated' ? (
          <p className="muted" role="status">
            Loading…
          </p>
        ) : (
          children
        )}
      </section>
    </main>
  );
}
