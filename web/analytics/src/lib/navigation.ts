import { resolve } from '$app/paths';
import { page } from '$app/state';
import { toStore } from 'svelte/store';

export function currentPage() {
  return toStore(() => ({
    params: page.params,
    url: new URL(page.url.href),
  }));
}

export function analyticsBasePath(): string {
  return resolve('/').replace(/\/$/, '');
}
