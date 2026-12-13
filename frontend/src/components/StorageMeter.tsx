'use client';

import { formatBytes } from '@/lib/format';
import { useStorage } from '@/lib/storage';

export function StorageMeter({ compact = false }: { compact?: boolean }) {
  const { usage } = useStorage();
  if (!usage) {
    return (
      <div className={`meter${compact ? ' meter-compact' : ''}`} aria-busy="true">
        <div className="meter-bar" />
        <span className="meter-text muted">Loading usage…</span>
      </div>
    );
  }
  const pct = usage.limit_bytes > 0 ? Math.min(100, (usage.used_bytes / usage.limit_bytes) * 100) : 100;
  const level = pct >= 95 ? 'danger' : pct >= 85 ? 'warn' : 'ok';
  return (
    <div className={`meter meter-${level}${compact ? ' meter-compact' : ''}`}>
      <div
        className="meter-bar"
        role="progressbar"
        aria-label="Storage used"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={Math.round(pct)}
        aria-valuetext={`${formatBytes(usage.used_bytes)} of ${formatBytes(usage.limit_bytes)} used`}
      >
        <div className="meter-fill" style={{ width: `${Math.max(pct, usage.used_bytes > 0 ? 1.5 : 0)}%` }} />
      </div>
      <span className="meter-text">
        {formatBytes(usage.used_bytes)} of {formatBytes(usage.limit_bytes)} used
        {level === 'danger' && <strong> · almost full</strong>}
      </span>
    </div>
  );
}
