'use client';

import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { api, ApiError, type User } from './api';

const HEARTBEAT_MS = 60_000;

type AuthState = { status: 'loading' } | { status: 'anonymous' } | { status: 'authenticated'; user: User };

interface AuthContextValue {
  state: AuthState;
  login: (email: string, password: string) => Promise<void>;
  register: (input: { email: string; display_name: string; password: string }) => Promise<void>;
  resetPassword: (input: { email: string; temporary_password: string; new_password: string }) => Promise<void>;
  logout: () => Promise<void>;
  setUser: (user: User) => void;
}

const AuthContext = createContext<AuthContextValue | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const [state, setState] = useState<AuthState>({ status: 'loading' });

  // Ask the backend who we are.
  useEffect(() => {
    let cancelled = false;
    api
      .me()
      .then(({ user }) => {
        if (!cancelled) setState({ status: 'authenticated', user });
      })
      .catch(() => {
        if (!cancelled) setState({ status: 'anonymous' });
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const signedIn = state.status === 'authenticated';
  useEffect(() => {
    if (!signedIn) return;
    const ping = () => {
      api.me().catch((e: unknown) => {
        // The session ended (expired or revoked elsewhere): show the sign-in page rather than a UI whose every request fails.
        if (e instanceof ApiError && e.status === 401) setState({ status: 'anonymous' });
      });
    };
    const timer = setInterval(ping, HEARTBEAT_MS);
    const onVisible = () => {
      if (document.visibilityState === 'visible') ping();
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [signedIn]);

  const login = useCallback(async (email: string, password: string) => {
    const { user } = await api.login({ email, password });
    setState({ status: 'authenticated', user });
  }, []);

  const register = useCallback(async (input: { email: string; display_name: string; password: string }) => {
    const { user } = await api.register(input);
    setState({ status: 'authenticated', user });
  }, []);

  const resetPassword = useCallback(async (input: { email: string; temporary_password: string; new_password: string }) => {
    const { user } = await api.resetPassword(input);
    setState({ status: 'authenticated', user });
  }, []);

  const logout = useCallback(async () => {
    try {
      await api.logout();
    } finally {
      setState({ status: 'anonymous' });
    }
  }, []);

  const setUser = useCallback((user: User) => setState({ status: 'authenticated', user }), []);

  const value = useMemo(() => ({ state, login, register, resetPassword, logout, setUser }), [state, login, register, resetPassword, logout, setUser]);
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error('useAuth must be used inside <AuthProvider>');
  return ctx;
}
