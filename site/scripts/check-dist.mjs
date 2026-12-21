// Checks the built site (site/dist) after `astro build`: every internal link,
// anchor and image resolves, every content image has alt text, and page layouts
// keep their side padding on a phone. Exits 1 with one line per problem.
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const dist = join(dirname(fileURLToPath(import.meta.url)), '..', 'dist');
const BASE = '/karya';
const problems = [];

const files = readdirSync(dist, { recursive: true }).map(String);
const pages = files.filter((f) => f.endsWith('.html'));
const html = new Map(pages.map((f) => [f, readFileSync(join(dist, f), 'utf8')]));

// resolve maps a site path (/karya/blog/) to its file in dist, or null.
function resolve(path) {
  const rel = decodeURIComponent(path.slice(BASE.length)).replace(/^\//, '');
  for (const f of [rel, join(rel, 'index.html')]) {
    if (f && existsSync(join(dist, f)) && statSync(join(dist, f)).isFile()) return f;
  }
  return null;
}

for (const [page, body] of html) {
  const url = new URL('http://site' + BASE + '/' + page.replace(/index\.html$/, ''));
  for (const [, kind, raw] of body.matchAll(/\s(href|src)="([^"]*)"/g)) {
    const to = new URL(raw.replaceAll('&amp;', '&'), url);
    if (to.host !== 'site') continue;
    const file = to.pathname.startsWith(BASE) ? resolve(to.pathname) : null;
    if (!file) problems.push(`${page}: ${kind} ${raw} does not exist`);
    else if (to.hash && html.has(file) && !html.get(file).includes(`id="${decodeURIComponent(to.hash.slice(1))}"`)) {
      problems.push(`${page}: ${raw} has no such anchor`);
    }
  }
  const main = body.slice(body.indexOf('<main'), body.indexOf('</main>'));
  for (const [img] of main.matchAll(/<img\b[^>]*>/g)) {
    if (!/\salt="[^"]+"/.test(img)) problems.push(`${page}: image without alt text: ${img}`);
  }
}

// .page sits on the same element as .container, which sets the side padding.
// A `padding` shorthand there resets it, and text runs into the screen edge.
const css = files.filter((f) => f.endsWith('.css')).map((f) => readFileSync(join(dist, f), 'utf8')).join('\n');
const pageRules = [...css.matchAll(/(?:^|[{},])\s*\.page\s*\{([^}]*)\}/g)].map((m) => m[1]);
if (!pageRules.length) problems.push('css: no .page rule found');
if (pageRules.some((r) => /(?:^|;)\s*padding(?:-inline|-left|-right)?\s*:/.test(r))) {
  problems.push('css: .page overrides the side padding of .container');
}

// A single bare 1fr column grows to its widest code line and makes the page
// scroll sideways on a phone; minmax(0, 1fr) lets the code block scroll instead.
if (/grid-template-columns:\s*1fr\s*[;}]/.test(css)) {
  problems.push('css: a grid has a bare 1fr column; use minmax(0, 1fr)');
}

if (problems.length) {
  console.error(problems.join('\n'));
  process.exit(1);
}
console.log(`check-dist: ${pages.length} pages ok`);
