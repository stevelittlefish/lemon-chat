import { marked } from './vendor/marked.esm.js';
import katex from './vendor/katex.esm.js';
import DOMPurify from './vendor/dompurify.esm.js';
import { icon } from './icons.js';
import { copyToClipboard } from './utils.js';

marked.setOptions({ breaks: true });

marked.use({
  extensions: [
    {
      name: 'blockMath',
      level: 'block',
      start(src) { return src.indexOf('$$'); },
      tokenizer(src) {
        const match = src.match(/^\$\$([\s\S]+?)\$\$/);
        if (match) return { type: 'blockMath', raw: match[0], text: match[1].trim() };
      },
      renderer(token) {
        return katex.renderToString(token.text, { displayMode: true, throwOnError: false });
      },
    },
    {
      name: 'inlineMath',
      level: 'inline',
      start(src) { return src.indexOf('$'); },
      tokenizer(src) {
        const match = src.match(/^\$([^\$\n]+?)\$/);
        if (match) return { type: 'inlineMath', raw: match[0], text: match[1].trim() };
      },
      renderer(token) {
        return katex.renderToString(token.text, { displayMode: false, throwOnError: false });
      },
    },
  ],
});

export function render(text) {
  const div = document.createElement('div');
  div.innerHTML = DOMPurify.sanitize(marked.parse(text), {
    FORBID_TAGS: ['style', 'marquee', 'blink', 'frame', 'frameset', 'iframe', 'object', 'embed', 'applet', 'link', 'meta'],
  });
  // All links in rendered content are external — open them in a new tab.
  div.querySelectorAll('a').forEach((a) => {
    a.setAttribute('target', '_blank');
    a.setAttribute('rel', 'noopener');
    if (/^S\d+$/.test(a.textContent.trim())) {
      a.classList.add('source-citation');
    }
  });
  // Wrap each code block so it gets a copy button pinned to its top-right
  // corner (outside the <pre>, so it stays put when the code scrolls).
  div.querySelectorAll('pre').forEach((pre) => {
    const wrap = document.createElement('div');
    wrap.className = 'code-block';
    pre.replaceWith(wrap);
    wrap.innerHTML = `<button type="button" class="code-copy-btn" title="Copy code" aria-label="Copy code">${icon('copy', 14)}</button>`;
    wrap.prepend(pre);
  });
  return div.innerHTML;
}

// One delegated handler serves every rendered code block, including ones
// re-rendered during streaming.
document.addEventListener('click', async (e) => {
  const btn = e.target.closest('.code-copy-btn');
  if (!btn) return;
  const pre = btn.closest('.code-block')?.querySelector('pre');
  if (!pre) return;
  try {
    await copyToClipboard(pre.innerText.replace(/\n$/, ''));
    btn.innerHTML = icon('check', 14);
    btn.classList.add('copied');
    setTimeout(() => {
      btn.innerHTML = icon('copy', 14);
      btn.classList.remove('copied');
    }, 1500);
  } catch (err) {
    console.error(err);
  }
});
