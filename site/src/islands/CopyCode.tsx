import { useEffect } from 'react';

// Adds a copy button to every code block on the page (Markdown and Astro <Code>).
export default function CopyCode() {
  useEffect(() => {
    const blocks = Array.from(document.querySelectorAll<HTMLPreElement>('pre:not([data-nocopy])'));
    for (const pre of blocks) {
      if (pre.parentElement?.classList.contains('code-wrap')) continue;
      const wrap = document.createElement('div');
      wrap.className = 'code-wrap';
      pre.parentNode?.insertBefore(wrap, pre);
      wrap.appendChild(pre);
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'copy-btn';
      btn.textContent = 'Copy';
      btn.setAttribute('aria-label', 'Copy code to clipboard');
      btn.addEventListener('click', async () => {
        const text = pre.querySelector('code')?.innerText ?? pre.innerText;
        try {
          await navigator.clipboard.writeText(text.replace(/\n$/, ''));
          btn.textContent = 'Copied';
        } catch {
          btn.textContent = 'Press Ctrl+C';
        }
        setTimeout(() => (btn.textContent = 'Copy'), 1600);
      });
      wrap.appendChild(btn);
    }
  }, []);
  return null;
}
