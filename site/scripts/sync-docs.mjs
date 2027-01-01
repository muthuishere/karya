// Copies the public docs from the repo into src/content/docs with front matter.
// The repo's docs stay the source of truth; the site never edits them.
// Internal planning and design docs (docs/prd.md, docs/trd.md, docs/specs/, ...)
// are deliberately not published.
import { mkdirSync, readFileSync, writeFileSync, rmSync } from 'node:fs';
import { dirname, join, posix } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const root = join(here, '..', '..');
const out = join(here, '..', 'src', 'content', 'docs');
const REPO = 'https://github.com/muthuishere/karya';

const pages = [
  { from: 'docs/help.md', slug: 'help', order: 5, summary: 'Common problems and how to fix them yourself.' },
  { from: 'docs/usage.md', slug: 'usage', order: 10, summary: 'Every command: models, fallback, harnesses, /usage and prices.json, resume, rewind, compact, export, hooks, extensions, install.' },
  { from: 'docs/code-mode.md', slug: 'code-mode', order: 20, summary: 'The model writes short JavaScript that calls Karya tools, in an in-process REPL.' },
  { from: 'docs/ctl.md', slug: 'ctl', order: 30, summary: 'Drive a running terminal UI from scripts and tests.' },
  { from: 'docs/exec-provider.md', slug: 'exec-provider', order: 40, summary: 'Bring your own provider: any CLI, any ACP agent, or a small program.' },
  { from: 'core/wire/PROTOCOL.md', slug: 'wire-protocol', order: 50, summary: 'The NDJSON protocol between the per-folder server and its clients.' },
];
const bySource = new Map(pages.map((p) => [p.from, p.slug]));

// Escape <word> outside code spans so Markdown does not read it as HTML.
function escapeLine(line) {
  return line
    .split(/(`+[^`]*`+)/)
    .map((part, i) => (i % 2 === 1 ? part : part.replace(/</g, '&lt;').replace(/>(?=[^\s]|$)/g, (m, off, s) => (s[off - 1] && /[\w\]]/.test(s[off - 1]) ? '&gt;' : m))))
    .join('');
}

function rewriteLinks(text, from) {
  const dir = posix.dirname(from);
  return text.replace(/\]\(([^)\s]+)\)/g, (m, target) => {
    if (/^(https?:|mailto:|#)/.test(target)) return m;
    const [path, hash] = target.split('#');
    const resolved = posix.normalize(posix.join(dir, path));
    const slug = bySource.get(resolved);
    if (slug) return `](../${slug}/${hash ? '#' + hash : ''})`;
    return `](${REPO}/blob/main/${resolved}${hash ? '#' + hash : ''})`;
  });
}

function transform(src, from) {
  const lines = src.split('\n');
  let fence = false;
  return lines
    .map((line) => {
      if (/^\s*(```|~~~)/.test(line)) { fence = !fence; return line; }
      if (fence) return line;
      return rewriteLinks(escapeLine(line), from);
    })
    .join('\n');
}

rmSync(out, { recursive: true, force: true });
mkdirSync(out, { recursive: true });
for (const p of pages) {
  const src = readFileSync(join(root, p.from), 'utf8');
  const m = src.match(/^#\s+(.+)$/m);
  const title = (m ? m[1] : p.slug).replace(/`/g, '').replace(/"/g, '\\"');
  const body = m ? src.replace(m[0], '').trimStart() : src;
  const fm = `---\ntitle: "${title}"\nsummary: "${p.summary}"\norder: ${p.order}\nsource: ${p.from}\n---\n\n`;
  writeFileSync(join(out, `${p.slug}.md`), fm + transform(body, p.from));
}
console.log(`synced ${pages.length} docs`);
