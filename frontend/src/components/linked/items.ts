import type { KeyboardEvent } from 'react';

export function joinPath(parent: string, child: string) {
  return parent ? `${parent}/${child}` : child;
}

/** Moves focus between [data-item] elements with the arrow keys. */
export function moveItemFocus(event: KeyboardEvent) {
  if (!['ArrowRight', 'ArrowDown', 'ArrowLeft', 'ArrowUp'].includes(event.key)) return;
  event.preventDefault();
  const all = Array.from(document.querySelectorAll<HTMLElement>('[data-item]'));
  const index = all.indexOf(event.currentTarget as HTMLElement);
  const step = event.key === 'ArrowRight' || event.key === 'ArrowDown' ? 1 : -1;
  all[Math.min(all.length - 1, Math.max(0, index + step))]?.focus();
}
