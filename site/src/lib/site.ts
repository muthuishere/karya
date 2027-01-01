// Every internal link goes through u() so the /karya base is always applied.
const BASE = import.meta.env.BASE_URL.replace(/\/+$/, '');

export function u(path = '/'): string {
  if (/^(https?:|mailto:|#)/.test(path)) return path;
  const p = path.startsWith('/') ? path : '/' + path;
  return BASE + p;
}

export const VERSION = '0.2.0';
export const REPO = 'https://github.com/muthuishere/karya';
export const RELEASES = REPO + '/releases';
export const ISSUES = REPO + '/issues';
export const AUTHOR = 'muthuishere';
export const AUTHOR_URL = 'https://github.com/muthuishere';

export const NAV = [
  { href: '/harnesses/', label: 'Harnesses' },
  { href: '/features/', label: 'Features' },
  { href: '/install/', label: 'Install' },
  { href: '/docs/', label: 'Docs' },
  { href: '/docs/help/', label: 'Help' },
  { href: '/blog/', label: 'Blog' },
];
