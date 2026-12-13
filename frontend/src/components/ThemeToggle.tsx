'use client';

import { Icon } from './Icon';

export const THEME_STORAGE_KEY = 'pc-theme';

// Both icons are always rendered; CSS shows the right one based on html[data-theme].
export function ThemeToggle() {
  function toggle() {
    const root = document.documentElement;
    const next = root.dataset.theme === 'dark' ? 'light' : 'dark';
    root.dataset.theme = next;
    try {
      localStorage.setItem(THEME_STORAGE_KEY, next);
    } catch {
    }
  }

  return (
    <button type="button" className="icon-btn theme-toggle" onClick={toggle} aria-label="Toggle light and dark theme">
      <Icon name="sun" className="theme-icon-sun" />
      <Icon name="moon" className="theme-icon-moon" />
    </button>
  );
}
