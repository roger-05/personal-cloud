'use client';

import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { api, type StorageUsage } from './api';

interface StorageContextValue {
  usage: StorageUsage | null;
  refresh: () => Promise<void>;
}

const StorageContext = createContext<StorageContextValue | null>(null);

export function StorageProvider({ children }: { children: ReactNode }) {
  const [usage, setUsage] = useState<StorageUsage | null>(null);

  const refresh = useCallback(async () => {
    try {
      const res = await api.usage();
      setUsage(res.usage);
    } catch {
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const value = useMemo(() => ({ usage, refresh }), [usage, refresh]);
  return <StorageContext.Provider value={value}>{children}</StorageContext.Provider>;
}

export function useStorage(): StorageContextValue {
  const ctx = useContext(StorageContext);
  if (!ctx) throw new Error('useStorage must be used inside <StorageProvider>');
  return ctx;
}
