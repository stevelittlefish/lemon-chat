import { render as renderMarkdown } from './markdown.js';
import { icon } from './icons.js';
import { messages as msgApi, conversations as convApi } from './api.js';
import { copyToClipboard, escapeHtml, formatModelRate, reasoningLabel } from './utils.js';
import { createModal } from './modal.js';

// ── Artifact panel ───────────────────────────────────────────

const artifactPanel = document.getElementById('artifact-panel');
const artifactPanelTitle = document.getElementById('artifact-panel-title');
const artifactPanelFilename = document.getElementById('artifact-panel-filename');
const artifactPanelDownload = document.getElementById('artifact-panel-download');
const artifactPanelClose = document.getElementById('artifact-panel-close');
const artifactPanelBody = document.getElementById('artifact-panel-body');
const appEl = document.getElementById('app');
const mainEl = document.getElementById('main');

artifactPanelClose.addEventListener('click', closeArtifactPanel);

export function closeArtifactPanel() {
  artifactPanel.hidden = true;
  appEl.classList.remove('artifact-open');
}

async function openArtifactPanel(att) {
  artifactPanelTitle.textContent = att.title;
  artifactPanelFilename.textContent = att.filename;
  artifactPanelDownload.href = `/api/attachments/${att.id}?download=1`;
  artifactPanelDownload.setAttribute('download', att.filename);
  artifactPanelBody.className = 'artifact-panel-body';
  artifactPanelBody.innerHTML = `<p class="artifact-panel-loading">Loading…</p>`;
  artifactPanel.hidden = false;
  appEl.classList.add('artifact-open');

  try {
    const res = await fetch(`/api/attachments/${att.id}`);
    if (!res.ok) throw new Error(res.statusText);
    const text = await res.text();
    const ext = att.filename.split('.').pop().toLowerCase();
    if (ext === 'md') {
      artifactPanelBody.className = 'artifact-panel-body rendered-md';
      artifactPanelBody.innerHTML = renderMarkdown(text);
    } else {
      artifactPanelBody.className = 'artifact-panel-body';
      const pre = document.createElement('pre');
      pre.className = 'artifact-panel-pre';
      pre.textContent = text;
      artifactPanelBody.innerHTML = '';
      artifactPanelBody.appendChild(pre);
    }
  } catch {
    artifactPanelBody.innerHTML = `<p class="artifact-panel-loading">Could not load file.</p>`;
  }
}

function fileIconName(mimeType, filename) {
  const ext = (filename || '').split('.').pop().toLowerCase();
  const codeExts = ['py', 'js', 'ts', 'go', 'sh', 'html', 'css', 'json', 'rb', 'rs', 'cpp', 'c', 'java'];
  if (ext === 'md' || mimeType === 'text/markdown') return 'file-text';
  if (codeExts.includes(ext)) return 'file-code';
  return 'file';
}

// Max display box for inline images — keep in sync with .inline-image-img in app.css.
const IMG_MAX_W = 320;
const IMG_MAX_H = 240;

// Best guess at a generated image's size before the server reports it.
// Mirrors the 3:2 sizes in comfyui/workflows.toml; older generate_image_sdxl /
// _flux calls in history passed width and height directly.
const ASPECT_SIZES = { square: [1024, 1024], landscape: [1216, 832], portrait: [832, 1216] };

function guessImageSize(args) {
  if (Number(args?.width) > 0 && Number(args?.height) > 0) return [Number(args.width), Number(args.height)];
  return ASPECT_SIZES[args?.aspect_ratio] ?? ASPECT_SIZES.square;
}

// Size a placeholder to the exact box the finished image will render in, so
// swapping the image in causes no layout shift (and no scroll jump).
function sizeImagePlaceholder(div, width, height) {
  const scale = Math.min(IMG_MAX_W / width, IMG_MAX_H / height, 1);
  div.style.width = `${Math.round(width * scale)}px`;
  div.style.height = `${Math.round(height * scale)}px`;
}

// The tool result records the size the workflow actually used.
function imageSizeFromResult(result, args) {
  try {
    const r = JSON.parse(result);
    if (r.width > 0 && r.height > 0) return [r.width, r.height];
  } catch { /* not JSON, or no result yet */ }
  return guessImageSize(args);
}

function buildImagePlaceholder(width, height) {
  const div = document.createElement('div');
  div.className = 'image-placeholder';
  sizeImagePlaceholder(div, width, height);
  const label = document.createElement('span');
  label.className = 'image-placeholder-label';
  label.textContent = 'Generating image…';
  div.appendChild(label);
  return div;
}

function buildAttachmentError() {
  const div = document.createElement('div');
  div.className = 'image-placeholder image-placeholder--error';
  const label = document.createElement('span');
  label.className = 'image-placeholder-label';
  label.textContent = 'Image generation failed';
  div.appendChild(label);
  return div;
}

export function resolveAttachment(id, att) {
  const placeholder = document.querySelector(`[data-attachment-id="${id}"]`);
  if (!placeholder) return;
  if (!att) {
    placeholder.replaceWith(buildAttachmentError());
    return;
  }
  // Were we pinned to the bottom before any layout change? Capture this while the
  // (correctly-sized) placeholder is still in place so it reflects the true position.
  const stick = isNearBottom();
  const imgWrap = buildInlineImage(att);
  const imgTag = imgWrap.querySelector('img');
  // Carry the placeholder's reserved box onto the image so the swap doesn't
  // collapse before the bitmap decodes — the image is the same size, so this
  // makes the swap itself shift-free regardless of network timing.
  if (imgTag) {
    imgTag.style.width = placeholder.style.width;
    imgTag.style.height = placeholder.style.height;
  }
  placeholder.replaceWith(imgWrap);
  // A background image adds legibility padding across the whole thread, which
  // pushes content down. If we were at the bottom, follow the new scene.
  if (att.background) setBackground(att.id);
  if (stick) scrollToBottom();
}

let lightbox = null;
let lightboxClosing = false;
let lightboxImages = [];
let lightboxIndex = 0;

function isLightboxOpen() {
  return lightbox !== null && lightbox.classList.contains('is-open');
}

export function closeLightboxIfOpen() {
  if (lightboxClosing) {
    lightboxClosing = false;
    return true;
  }
  if (!isLightboxOpen()) return false;
  lightbox.classList.remove('is-open');
  return true;
}

function lightboxShow(index) {
  lightboxIndex = index;
  const { src, alt } = lightboxImages[index];
  lightbox.querySelector('.image-lightbox-img').src = src;
  lightbox.querySelector('.image-lightbox-img').alt = alt;
  lightbox.querySelector('.image-lightbox-prev').disabled = index === 0;
  lightbox.querySelector('.image-lightbox-next').disabled = index === lightboxImages.length - 1;
  const nav = lightbox.querySelector('.image-lightbox-nav');
  nav.classList.toggle('is-visible', lightboxImages.length >= 2);
  lightbox.querySelector('.image-lightbox-counter').textContent = `${index + 1} / ${lightboxImages.length}`;
}

// selector picks the gallery to page through: uploaded images and generated
// images are separate galleries.
function openLightbox(clickedSrc, selector) {
  if (!lightbox) {
    lightbox = document.createElement('div');
    lightbox.className = 'image-lightbox';
    lightbox.setAttribute('role', 'dialog');
    lightbox.setAttribute('aria-modal', 'true');

    const closeBtn = document.createElement('button');
    closeBtn.className = 'image-lightbox-close';
    closeBtn.setAttribute('aria-label', 'Close');
    closeBtn.innerHTML = icon('x', 18);
    closeBtn.addEventListener('click', e => { e.stopPropagation(); closeLightbox(); });

    const body = document.createElement('div');
    body.className = 'image-lightbox-body';
    body.addEventListener('click', closeLightbox);

    const lbImg = document.createElement('img');
    lbImg.className = 'image-lightbox-img';
    lbImg.addEventListener('click', e => e.stopPropagation());

    body.appendChild(lbImg);

    const nav = document.createElement('div');
    nav.className = 'image-lightbox-nav';
    nav.addEventListener('click', e => e.stopPropagation());

    const inner = document.createElement('div');
    inner.className = 'image-lightbox-nav-inner';

    const prevBtn = document.createElement('button');
    prevBtn.className = 'image-lightbox-prev';
    prevBtn.setAttribute('aria-label', 'Previous image');
    prevBtn.innerHTML = icon('chevron-left', 22);
    prevBtn.addEventListener('click', () => lightboxShow(lightboxIndex - 1));

    const counter = document.createElement('span');
    counter.className = 'image-lightbox-counter';

    const nextBtn = document.createElement('button');
    nextBtn.className = 'image-lightbox-next';
    nextBtn.setAttribute('aria-label', 'Next image');
    nextBtn.innerHTML = icon('chevron-right', 22);
    nextBtn.addEventListener('click', () => lightboxShow(lightboxIndex + 1));

    inner.appendChild(prevBtn);
    inner.appendChild(counter);
    inner.appendChild(nextBtn);
    nav.appendChild(inner);

    lightbox.appendChild(closeBtn);
    lightbox.appendChild(body);
    lightbox.appendChild(nav);
    document.body.appendChild(lightbox);

    document.addEventListener('keydown', e => {
      if (!isLightboxOpen()) return;
      if (e.key === 'Escape') { closeLightbox(); return; }
      if (e.key === 'ArrowLeft'  && lightboxIndex > 0) lightboxShow(lightboxIndex - 1);
      if (e.key === 'ArrowRight' && lightboxIndex < lightboxImages.length - 1) lightboxShow(lightboxIndex + 1);
    });
  }

  lightboxImages = Array.from(document.querySelectorAll(selector)).map(img => ({
    src: img.src,
    alt: img.alt,
  }));
  if (lightboxImages.length === 0) lightboxImages = [{ src: clickedSrc, alt: '' }];
  const idx = lightboxImages.findIndex(im => im.src === clickedSrc);
  lightboxShow(idx >= 0 ? idx : 0);
  lightbox.classList.add('is-open');
  history.pushState({ lightbox: true }, '');
}

function closeLightbox() {
  if (!isLightboxOpen()) return;
  lightbox.classList.remove('is-open');
  if (history.state?.lightbox) {
    lightboxClosing = true;
    history.back();
  }
}

// buildUserImageStrip renders a row of thumbnails for user-uploaded images
// attached to a sent message. Clicking a thumbnail opens the lightbox.
function buildUserImageStrip(atts) {
  const strip = document.createElement('div');
  strip.className = 'user-image-strip';
  for (const att of atts) {
    if (att.id == null) continue;
    const img = withRetry(document.createElement('img'));
    img.className = 'user-image-thumb';
    img.src = `/api/attachments/${att.id}`;
    img.alt = att.filename || 'Attached image';
    img.loading = 'lazy';
    img.addEventListener('click', () => openLightbox(img.src, '.user-image-thumb'));
    strip.appendChild(img);
  }
  return strip;
}

function buildInlineImage(att) {
  const wrap = document.createElement('div');
  wrap.className = 'inline-image-wrap';

  const img = withRetry(document.createElement('img'));
  img.className = 'inline-image-img';
  img.src = `/api/attachments/${att.id}`;
  img.alt = att.title || 'Generated image';
  img.loading = 'lazy';
  img.addEventListener('click', () => openLightbox(img.src, '.inline-image-img'));

  const actions = document.createElement('div');
  actions.className = 'inline-image-actions';

  const bgBtn = document.createElement('button');
  bgBtn.type = 'button';
  bgBtn.className = 'inline-image-btn';
  bgBtn.title = 'Set as background';
  bgBtn.setAttribute('aria-label', 'Set as background');
  bgBtn.innerHTML = icon('image', 14);
  bgBtn.addEventListener('click', async () => {
    const convId = att.conversation_id ?? currentConvId;
    if (!convId) return;
    bgBtn.disabled = true;
    try {
      await convApi.setBackground(convId, att.id);
      setBackground(att.id);
    } finally {
      bgBtn.disabled = false;
    }
  });

  const dlBtn = document.createElement('a');
  dlBtn.className = 'inline-image-btn';
  dlBtn.href = `/api/attachments/${att.id}?download=1`;
  dlBtn.setAttribute('download', att.filename || 'image.png');
  dlBtn.title = 'Download image';
  dlBtn.setAttribute('aria-label', 'Download image');
  dlBtn.innerHTML = icon('download', 14);

  actions.appendChild(bgBtn);
  actions.appendChild(dlBtn);
  wrap.appendChild(img);
  wrap.appendChild(actions);
  return wrap;
}

function buildAttachmentCard(att) {
  const card = document.createElement('div');
  card.className = 'attachment-card';

  const iconEl = document.createElement('div');
  iconEl.className = 'attachment-card-icon';
  iconEl.innerHTML = icon(fileIconName(att.mime_type, att.filename), 20);

  const info = document.createElement('div');
  info.className = 'attachment-card-info';
  const titleEl = document.createElement('div');
  titleEl.className = 'attachment-card-title';
  titleEl.textContent = att.title;
  const filenameEl = document.createElement('div');
  filenameEl.className = 'attachment-card-filename';
  filenameEl.textContent = att.filename;
  info.appendChild(titleEl);
  info.appendChild(filenameEl);

  const openBtn = document.createElement('button');
  openBtn.className = 'btn btn-secondary btn-sm attachment-card-open';
  openBtn.textContent = 'Open';
  openBtn.addEventListener('click', () => openArtifactPanel(att));

  card.appendChild(iconEl);
  card.appendChild(info);
  card.appendChild(openBtn);
  return card;
}

const threadEl = document.getElementById('thread');
const container = document.getElementById('thread-container');

let userScrolledDuringStream = false;
let programmaticScroll = false;
let forkHandler = null;
let currentConvId = null;

export function setConversationId(id) {
  currentConvId = id;
}

export function setBackground(attachmentId) {
  if (attachmentId) {
    mainEl.style.setProperty('--thread-bg-url', `url('/api/attachments/${attachmentId}')`);
    mainEl.classList.add('has-bg');
  } else {
    mainEl.style.removeProperty('--thread-bg-url');
    mainEl.classList.remove('has-bg');
  }
}

export function setForkHandler(fn) {
  forkHandler = fn;
}

// Avatar context — set by app.js whenever the active conversation changes.
let avatarCtx = {
  userId: null,
  userHasAvatar: false,
  characterId: null,       // for the streaming placeholder (no message yet)
  characterHasAvatar: false,
  characterMap: new Map(), // characterId → has_avatar, covers all loaded characters
};

export function setAvatarContext(ctx) {
  avatarCtx = { ...ctx };
}

// wheel fires before position changes and never fires for programmatic scrolls,
// so it reliably detects upward-scroll intent without the rAF race.
container.addEventListener('wheel', (e) => {
  if (e.deltaY < 0) userScrolledDuringStream = true;
}, { passive: true });

// Fallback for touch and keyboard (Page Up, arrow keys): scroll fires after
// position changes, so we guard against programmatic scrolls here.
container.addEventListener('scroll', () => {
  if (programmaticScroll) return;
  if (!isNearBottom()) userScrolledDuringStream = true;
}, { passive: true });

function isNearBottom() {
  return container.scrollHeight - container.scrollTop - container.clientHeight < 120;
}

export function showEmpty() {
  threadEl.innerHTML = `
    <div class="thread-empty">
      <img src="/assets/lemon-slice.svg" alt="">
      <p>start a conversation</p>
    </div>
  `;
}

export function showPicker(models, characters, onSelect) {
  // Top section: the default (gold star) then recommended characters (silver).
  const defaultChar = characters.find(c => c.is_default) ?? null;
  const recommended = characters.filter(c => c.is_recommended && !c.is_default);
  const featured    = defaultChar ? [defaultChar, ...recommended] : recommended;
  const restChars   = characters.filter(c => !c.is_default && !c.is_recommended);

  function charCard(c) {
    const featuredCard = c.is_default || c.is_recommended;
    const star = c.is_default
      ? `<span class="picker-card-star" title="Default">${icon('star', 11)}</span>`
      : c.is_recommended ? `<span class="picker-card-star picker-card-star--silver" title="Recommended">${icon('star', 11)}</span>` : '';
    return `
      <button class="picker-card${featuredCard ? ' picker-card--featured' : ''}" data-type="character" data-id="${c.id}">
        ${star}
        ${c.has_avatar
          ? `<div class="picker-card-avatar"><img src="/api/characters/${c.id}/avatar" alt=""></div>`
          : `<div class="picker-card-avatar picker-card-avatar--placeholder">${icon('drama', 20)}</div>`
        }
        <span class="picker-card-name">${escapeHtml(c.name)}</span>
      </button>`;
  }

  const modelCards = models.map(m => {
    const rate = formatModelRate(m, { unit: false });
    return `
    <button class="picker-card" data-type="model" data-name="${escapeHtml(m.name)}">
      <span class="picker-card-icon">${icon('cpu', 22)}</span>
      <span class="picker-card-name">${escapeHtml(m.display_name)}</span>
      ${rate ? `<span class="picker-card-price" title="per 1M tokens (input / output)">${rate}</span>` : ''}
      ${m.oauth ? `<span class="picker-card-oauth" title="Authenticated via connected OpenAI account">oauth</span>` : ''}
    </button>
  `;
  }).join('');

  threadEl.innerHTML = `
    <div class="picker">
      ${featured.length ? `
        <div class="picker-section">
          <div class="picker-section-label">${recommended.length ? 'recommended' : 'default'}</div>
          <div class="picker-grid">${featured.map(charCard).join('')}</div>
        </div>
      ` : ''}
      <div class="picker-section">
        <div class="picker-section-label">models</div>
        <div class="picker-grid">${modelCards}</div>
      </div>
      ${restChars.length ? `
        <div class="picker-section">
          <div class="picker-section-label">characters</div>
          <div class="picker-grid">${restChars.map(charCard).join('')}</div>
        </div>
      ` : ''}
    </div>
  `;

  threadEl.querySelectorAll('.picker-card-avatar img').forEach(withRetry);

  threadEl.querySelectorAll('.picker-card').forEach(btn => {
    btn.addEventListener('click', () => {
      const sel = btn.dataset.type === 'model'
        ? { type: 'model', name: btn.dataset.name }
        : { type: 'character', id: Number(btn.dataset.id) };
      onSelect(sel);
    });
  });
}


export function renderMessages(msgs) {
  threadEl.innerHTML = '';
  // Skip role="tool" messages (merged into tool_interactions by the server).
  // Merge consecutive tool-call-only assistant messages into one bubble to match streaming.
  const visible = [];
  for (const msg of msgs) {
    if (msg.role === 'tool') continue;
    // A turn with its own reasoning stays a separate bubble, as it streamed.
    if (msg.role === 'assistant' && !msg.content && !msg.reasoning && msg.tool_interactions?.length && visible.length > 0) {
      const last = visible[visible.length - 1];
      if (last.role === 'assistant') {
        visible[visible.length - 1] = {
          ...last,
          tool_interactions: [...(last.tool_interactions || []), ...msg.tool_interactions],
        };
        continue;
      }
    }
    visible.push(msg);
  }
  if (!visible.length) {
    showEmpty();
    return;
  }
  let lastDk = null;
  let prevSender = null;
  for (const msg of visible) {
    const dk = msgDateKey(msg.created_at);
    if (dk && dk !== lastDk) {
      threadEl.appendChild(buildDateSep(msg.created_at));
      lastDk = dk;
      prevSender = null;
    }
    const key = senderKey(msg.role, msg.character_id ?? null);
    threadEl.appendChild(buildMessage(msg, key === prevSender));
    prevSender = key;
  }
  scrollToBottom();
}

export function appendMessage(role, content, assistantName, characterId = null, attachments = []) {
  removeEmpty();
  const key = senderKey(role, characterId);
  const hideAvatar = key === lastThreadSenderKey();
  const el = buildMessage({ role, content, name: assistantName, character_id: characterId, attachments, created_at: new Date().toISOString() }, hideAvatar);
  threadEl.appendChild(el);
  scrollToBottom();
  return el;
}

// Adds a typing indicator and returns a controller to stream text into it.
export function startStreaming() {
  removeEmpty();
  userScrolledDuringStream = false;

  const wrapper = document.createElement('div');
  wrapper.className = 'message assistant';
  const streamSenderKey = senderKey('assistant', avatarCtx.characterId);
  wrapper.dataset.sender = streamSenderKey;

  const streamIsConsecutive = streamSenderKey === lastThreadSenderKey();
  const avatarEl = buildAvatar('assistant', avatarCtx.characterId, streamIsConsecutive);
  if (avatarEl) wrapper.appendChild(avatarEl);

  const colEl = document.createElement('div');
  colEl.className = 'message-col';

  const roleEl = streamIsConsecutive ? null : document.createElement('div');
  if (roleEl) {
    roleEl.className = 'message-role';
    roleEl.textContent = '';
    colEl.appendChild(roleEl);
  }

  const contentEl = document.createElement('div');
  contentEl.className = 'message-content';
  contentEl.innerHTML = typingIndicatorHTML();

  colEl.appendChild(contentEl);
  wrapper.appendChild(colEl);
  threadEl.appendChild(wrapper);
  scrollToBottom();

  let accumulated = '';
  let streamStats = null;
  let streamMsgId = null;
  const streamStartedAt = new Date().toISOString();
  let toolCallsEl = null; // lazy-created container for tool call entries
  const toolCallEls = new Map(); // id → .tool-call element for result updates
  const pendingImages = new Map(); // tool call id → placeholder element
  let hasImages = false; // true once any inline image is committed
  let waitingEl = null; // typing indicator shown while a tool call is running after text has streamed
  let incompleteNote = null; // set when the model failed partway through this reply
  let thinking = null; // lazy-created thinking block (buildThinkingEl controller)
  let thinkingText = '';
  let thinkingDirty = false; // thinkingText changed since the block was last rendered

  function showWaiting() {
    if (waitingEl) return;
    waitingEl = document.createElement('div');
    waitingEl.className = 'message-content';
    waitingEl.innerHTML = typingIndicatorHTML();
    colEl.appendChild(waitingEl);
  }

  function hideWaiting() {
    if (!waitingEl) return;
    waitingEl.remove();
    waitingEl = null;
  }

  // Re-rendering markdown is O(length), so doing it per token is O(n²) over a
  // long answer. Coalesce deltas and render at most once per animation frame.
  let renderFrame = 0;
  function renderStreaming() {
    renderFrame = 0;
    if (thinkingDirty) {
      thinking.setText(thinkingText);
      thinkingDirty = false;
    }
    if (accumulated || !thinking) contentEl.innerHTML = renderMarkdown(accumulated) || typingIndicatorHTML();
    if (!userScrolledDuringStream) scrollToBottom();
  }
  // The thinking block opens while the model thinks and folds away once it
  // moves on to the answer or a tool call.
  function endThinking() {
    if (!thinking) return;
    if (thinkingDirty) {
      thinking.setText(thinkingText);
      thinkingDirty = false;
    }
    thinking.done();
  }
  function cancelRender() {
    if (renderFrame) cancelAnimationFrame(renderFrame);
    renderFrame = 0;
  }

  return {
    setName(name) {
      if (roleEl) roleEl.textContent = name;
    },
    appendThinking(delta) {
      if (!thinking) {
        thinking = buildThinkingEl({ open: true });
        colEl.insertBefore(thinking.el, roleEl ? roleEl.nextSibling : colEl.firstChild);
      }
      thinkingText += delta;
      thinkingDirty = true;
      if (!renderFrame) renderFrame = requestAnimationFrame(renderStreaming);
    },
    append(delta) {
      hideWaiting();
      if (!accumulated) endThinking();
      accumulated += delta;
      if (!renderFrame) renderFrame = requestAnimationFrame(renderStreaming);
    },
    setStats(stats) {
      streamStats = stats;
    },
    setIncomplete(msg) {
      incompleteNote = msg;
    },
    setMessageId(id) {
      streamMsgId = id;
    },
    addToolCall(toolCall) {
      endThinking();
      if (!toolCallsEl) {
        toolCallsEl = document.createElement('div');
        toolCallsEl.className = 'tool-calls';
        // If text has already streamed, place tool calls after the content element.
        if (accumulated) {
          colEl.appendChild(toolCallsEl);
        } else {
          colEl.insertBefore(toolCallsEl, contentEl);
        }
      }
      const el = buildToolCallEl(toolCall.name, toolCall.args ?? null, null);
      if (toolCall.id) toolCallEls.set(toolCall.id, el);
      toolCallsEl.appendChild(el);
      if (toolCall.name.startsWith('generate_image') && toolCall.id) {
        const placeholder = buildImagePlaceholder(...guessImageSize(toolCall.args));
        if (accumulated) {
          colEl.insertBefore(placeholder, waitingEl ?? null);
        } else {
          colEl.insertBefore(placeholder, contentEl);
        }
        pendingImages.set(toolCall.id, placeholder);
      }
      if (accumulated) showWaiting();
      if (!userScrolledDuringStream) scrollToBottom();
    },
    updateToolCallResult({ id, result }) {
      const el = toolCallEls.get(id);
      if (!el) return;
      const details = el.querySelector('.tool-call-details');
      if (details) details.appendChild(buildToolCallSection('result', result));
    },
    addAttachment(att) {
      if (att.mime_type?.startsWith('image/') && att.tool_call_id) {
        if (att.status === 'pending') {
          // Tag the existing placeholder so the WS handler can find and replace it.
          const placeholder = pendingImages.get(att.tool_call_id);
          if (placeholder) {
            placeholder.dataset.attachmentId = att.id;
            // The server now knows the real size (the workflow picked it).
            if (att.width > 0 && att.height > 0) sizeImagePlaceholder(placeholder, att.width, att.height);
            pendingImages.delete(att.tool_call_id);
          }
          return;
        }
        const imgWrap = buildInlineImage(att);
        const imgTag = imgWrap.querySelector('img');
        if (imgTag) {
          imgTag.addEventListener('load', () => {
            if (att.background) setBackground(att.id);
            if (!userScrolledDuringStream) scrollToBottom();
          }, { once: true });
        }
        const placeholder = pendingImages.get(att.tool_call_id);
        if (placeholder) {
          placeholder.replaceWith(imgWrap);
          pendingImages.delete(att.tool_call_id);
        } else {
          // Fallback: no placeholder was pre-created — insert after tool calls.
          if (waitingEl) colEl.insertBefore(imgWrap, waitingEl);
          else if (accumulated) colEl.appendChild(imgWrap);
          else colEl.insertBefore(imgWrap, contentEl);
        }
        hasImages = true;
      } else {
        colEl.appendChild(buildAttachmentCard(att));
      }
      if (!userScrolledDuringStream) scrollToBottom();
    },
    finish() {
      cancelRender();
      hideWaiting();
      endThinking();
      const shouldScroll = !userScrolledDuringStream;
      userScrolledDuringStream = false;
      if (!accumulated && !hasImages && !toolCallsEl && !thinking) {
        wrapper.remove();
        return;
      }
      if (accumulated) {
        contentEl.innerHTML = renderMarkdown(accumulated);
        if (incompleteNote) {
          const note = document.createElement('p');
          note.className = 'message-stopped message-stopped--error';
          note.textContent = incompleteNote;
          colEl.appendChild(note);
        }
        colEl.appendChild(buildFooter({ ...(streamStats || {}), role: 'assistant', id: streamMsgId, created_at: streamStartedAt }, accumulated));
      } else {
        // Tool calls / images / thinking only — remove the empty typing-indicator contentEl.
        contentEl.remove();
      }
      if (shouldScroll) scrollToBottom();
    },
    truncate() {
      cancelRender();
      endThinking();
      userScrolledDuringStream = false;
      if (!accumulated && !hasImages && !thinking) {
        wrapper.remove();
        return;
      }
      if (accumulated) {
        contentEl.innerHTML = renderMarkdown(accumulated);
        const stopNote = document.createElement('p');
        stopNote.className = 'message-stopped';
        stopNote.textContent = 'stopped';
        colEl.appendChild(stopNote);
        colEl.appendChild(buildFooter({ ...(streamStats || {}), role: 'assistant', id: streamMsgId, created_at: streamStartedAt }, accumulated));
      } else {
        contentEl.remove();
        if (thinking) {
          // Stopped while still thinking: nothing is saved, but show what was there.
          const stopNote = document.createElement('p');
          stopNote.className = 'message-stopped';
          stopNote.textContent = 'stopped';
          colEl.appendChild(stopNote);
        }
      }
    },
    error(msg) {
      cancelRender();
      userScrolledDuringStream = false;
      contentEl.textContent = msg;
      contentEl.style.color = 'var(--danger)';
    },
  };
}

function formatTime(isoStr) {
  if (!isoStr) return '';
  const d = new Date(isoStr);
  if (isNaN(d)) return '';
  const h = d.getHours();
  const m = String(d.getMinutes()).padStart(2, '0');
  return `${h % 12 || 12}:${m}${h < 12 ? 'am' : 'pm'}`;
}

function formatDate(isoStr) {
  if (!isoStr) return '';
  const d = new Date(isoStr);
  if (isNaN(d)) return '';
  const weekday = d.toLocaleDateString('en-GB', { weekday: 'long' });
  const day = d.getDate();
  const month = d.toLocaleDateString('en-GB', { month: 'long' });
  const label = `${weekday} ${day} ${month}`;
  return d.getFullYear() !== new Date().getFullYear() ? `${label} ${d.getFullYear()}` : label;
}

function msgDateKey(isoStr) {
  if (!isoStr) return '';
  const d = new Date(isoStr);
  if (isNaN(d)) return '';
  return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`;
}

function buildDateSep(isoStr) {
  const el = document.createElement('div');
  el.className = 'date-sep';
  const span = document.createElement('span');
  span.textContent = formatDate(isoStr);
  el.appendChild(span);
  return el;
}

// Retry a failed image load once with a cache-busting param.
function withRetry(img) {
  img.onerror = () => {
    img.onerror = null;
    const base = img.src.split('?')[0];
    setTimeout(() => { img.src = `${base}?r=${Date.now()}`; }, 800);
  };
  return img;
}

function senderKey(role, characterId) {
  if (role === 'user') return 'user';
  return characterId ? `assistant:${characterId}` : 'assistant';
}

function lastThreadSenderKey() {
  const msgs = threadEl.querySelectorAll('.message[data-sender]');
  return msgs.length ? msgs[msgs.length - 1].dataset.sender : null;
}

function buildAvatar(role, msgCharacterId, ghost = false) {
  const el = document.createElement('div');
  el.className = ghost ? 'avatar-chat avatar-chat--ghost' : 'avatar-chat';
  if (ghost) return el;

  if (role === 'user') {
    if (avatarCtx.userHasAvatar && avatarCtx.userId) {
      const img = withRetry(document.createElement('img'));
      img.src = `/api/users/${avatarCtx.userId}/avatar`;
      img.alt = '';
      el.appendChild(img);
    } else {
      el.classList.add('avatar-chat--placeholder');
      el.innerHTML = icon('user', 28);
    }
    return el;
  }

  // assistant — use the character ID stored on the message (or passed explicitly for streaming)
  const charId = msgCharacterId;
  if (!charId) {
    el.classList.add('avatar-chat--placeholder');
    el.innerHTML = icon('cpu', 28);
    return el;
  }
  const hasAvatar = avatarCtx.characterMap.has(charId)
    ? avatarCtx.characterMap.get(charId)
    : (charId === avatarCtx.characterId ? avatarCtx.characterHasAvatar : false);
  if (hasAvatar) {
    const img = withRetry(document.createElement('img'));
    img.src = `/api/characters/${charId}/avatar`;
    img.alt = '';
    el.appendChild(img);
  } else {
    el.classList.add('avatar-chat--placeholder');
    el.innerHTML = icon('drama', 28);
  }
  return el;
}


// Collapsible block showing a model's reasoning. Returns { el, setText, done }:
// setText replaces the body text; done relabels it "thought" and collapses it,
// unless the user has opened or closed it themselves.
function buildThinkingEl({ open = false } = {}) {
  const container = document.createElement('div');
  container.className = 'thinking';

  const toggle = document.createElement('button');
  toggle.className = 'tool-call-toggle thinking-toggle';
  toggle.setAttribute('aria-expanded', String(open));
  toggle.innerHTML = `<span class="tool-call-icon">${icon('brain', 12)}</span>`
    + `<span class="tool-call-name">${open ? 'thinking' : 'thought'}</span>`
    + `<span class="tool-call-chevron">${icon('chevron-down', 12)}</span>`;
  const label = toggle.querySelector('.tool-call-name');

  const body = document.createElement('div');
  body.className = 'thinking-body';
  body.hidden = !open;

  let userToggled = false;
  toggle.addEventListener('click', () => {
    userToggled = true;
    const expanded = toggle.getAttribute('aria-expanded') === 'true';
    toggle.setAttribute('aria-expanded', String(!expanded));
    body.hidden = expanded;
  });

  container.appendChild(toggle);
  container.appendChild(body);

  return {
    el: container,
    setText(text) {
      const pinned = body.scrollHeight - body.scrollTop - body.clientHeight < 24;
      // Plain text: reasoning is scratch work full of * and _ (arithmetic,
      // identifiers) that markdown would mangle into emphasis.
      body.textContent = text;
      if (pinned) body.scrollTop = body.scrollHeight;
    },
    done() {
      label.textContent = 'thought';
      if (userToggled) return;
      toggle.setAttribute('aria-expanded', 'false');
      body.hidden = true;
    },
  };
}

function buildToolCallSection(label, text) {
  const section = document.createElement('div');
  section.className = 'tool-call-section';
  const labelEl = document.createElement('div');
  labelEl.className = 'tool-call-section-label';
  labelEl.textContent = label;
  const pre = document.createElement('pre');
  pre.className = 'tool-call-code';
  pre.textContent = text;
  section.appendChild(labelEl);
  section.appendChild(pre);
  return section;
}

function buildToolCallEl(name, args, result) {
  const container = document.createElement('div');
  container.className = 'tool-call';

  const toggle = document.createElement('button');
  toggle.className = 'tool-call-toggle';
  toggle.setAttribute('aria-expanded', 'false');

  const iconEl = document.createElement('span');
  iconEl.className = 'tool-call-icon';
  iconEl.innerHTML = icon('settings', 12);

  const nameEl = document.createElement('span');
  nameEl.className = 'tool-call-name';
  nameEl.textContent = name;

  const chevron = document.createElement('span');
  chevron.className = 'tool-call-chevron';
  chevron.innerHTML = icon('chevron-down', 12);

  toggle.appendChild(iconEl);
  toggle.appendChild(nameEl);
  toggle.appendChild(chevron);

  const details = document.createElement('div');
  details.className = 'tool-call-details';
  details.hidden = true;

  if (args !== null && args !== undefined) {
    const argsText = typeof args === 'string' ? args : JSON.stringify(args, null, 2);
    details.appendChild(buildToolCallSection('args', argsText));
  }

  if (result !== null && result !== undefined) {
    details.appendChild(buildToolCallSection('result', result));
  }

  toggle.addEventListener('click', () => {
    const expanded = toggle.getAttribute('aria-expanded') === 'true';
    toggle.setAttribute('aria-expanded', String(!expanded));
    details.hidden = expanded;
  });

  container.appendChild(toggle);
  container.appendChild(details);
  return container;
}

function buildMessage(msg, hideAvatar = false) {
  const wrapper = document.createElement('div');
  wrapper.className = `message ${msg.role}`;
  wrapper.dataset.sender = senderKey(msg.role, msg.character_id ?? null);

  const avatarEl = buildAvatar(msg.role, msg.character_id ?? null, hideAvatar);
  if (avatarEl) wrapper.appendChild(avatarEl);

  const colEl = document.createElement('div');
  colEl.className = 'message-col';

  if (!hideAvatar) {
    const roleEl = document.createElement('div');
    roleEl.className = 'message-role';
    roleEl.textContent = msg.role === 'user' ? (msg.name || 'you') : (msg.name || msg.role);
    colEl.appendChild(roleEl);
  }

  if (msg.role === 'user' && msg.attachments?.length) {
    colEl.appendChild(buildUserImageStrip(msg.attachments));
  }

  if (msg.role === 'assistant' && msg.reasoning) {
    const thinking = buildThinkingEl();
    thinking.setText(msg.reasoning);
    thinking.done();
    colEl.appendChild(thinking.el);
  }

  if (msg.content) {
    const contentEl = document.createElement('div');
    contentEl.className = 'message-content';
    contentEl.innerHTML = renderMarkdown(msg.content);
    colEl.appendChild(contentEl);
  }

  if (msg.tool_interactions?.length) {
    const tcEl = document.createElement('div');
    tcEl.className = 'tool-calls';
    for (const ti of msg.tool_interactions) {
      const args = ti.args ?? null;
      const argsText = args != null ? JSON.stringify(args, null, 2) : null;
      tcEl.appendChild(buildToolCallEl(ti.name, argsText, ti.result || null));
    }
    colEl.appendChild(tcEl);
    for (const ti of msg.tool_interactions) {
      if (!ti.attachment) continue;
      if (ti.attachment.mime_type?.startsWith('image/')) {
        if (ti.attachment.status === 'error') {
          colEl.appendChild(buildAttachmentError());
        } else if (ti.attachment.status === 'pending') {
          // Still generating — render a correctly-sized placeholder the WS
          // attachment_ready/_error event can later resolve in place.
          const ph = buildImagePlaceholder(...imageSizeFromResult(ti.result, ti.args));
          ph.dataset.attachmentId = ti.attachment.id;
          colEl.appendChild(ph);
        } else {
          colEl.appendChild(buildInlineImage(ti.attachment));
        }
      } else {
        colEl.appendChild(buildAttachmentCard(ti.attachment));
      }
    }
  }

  colEl.appendChild(buildFooter(msg, msg.content));

  wrapper.appendChild(colEl);
  return wrapper;
}

function hasStats(msg) {
  return msg.prompt_tokens != null || msg.completion_tokens != null || msg.total_time_ms != null;
}

// ── Markdown modal ───────────────────────────────────────────

let _mdModal = null;

function getMdModal() {
  if (_mdModal) return _mdModal;

  const { overlay, dialog, open, close } = createModal('Raw markdown');
  overlay.className = 'md-modal';
  dialog.className = 'md-modal-dialog';

  const head = document.createElement('div');
  head.className = 'md-modal-head';

  const eyebrow = document.createElement('span');
  eyebrow.className = 'md-modal-eyebrow';
  eyebrow.textContent = 'Raw markdown';

  const actions = document.createElement('div');
  actions.className = 'md-modal-actions';

  const pre = document.createElement('pre');
  pre.className = 'md-modal-pre';

  const copyBtn = document.createElement('button');
  copyBtn.className = 'btn btn-secondary btn-sm';
  const copyLabel = document.createElement('span');
  copyLabel.textContent = 'Copy';
  copyBtn.appendChild(copyLabel);
  copyBtn.addEventListener('click', async () => {
    await copyToClipboard(pre.textContent);
    copyLabel.textContent = 'Copied';
    setTimeout(() => { copyLabel.textContent = 'Copy'; }, 1500);
  });

  const closeBtn = document.createElement('button');
  closeBtn.className = 'md-modal-x';
  closeBtn.setAttribute('aria-label', 'Close');
  closeBtn.innerHTML = icon('x', 14);
  closeBtn.addEventListener('click', close);

  actions.appendChild(copyBtn);
  actions.appendChild(closeBtn);
  head.appendChild(eyebrow);
  head.appendChild(actions);

  dialog.appendChild(head);
  dialog.appendChild(pre);

  _mdModal = { overlay, open, close, pre };
  return _mdModal;
}

function openMdModal(content) {
  const modal = getMdModal();
  modal.pre.textContent = content;
  modal.open();
}

// ── Fork confirmation modal ──────────────────────────────────

let _forkModal = null;

function getForkModal() {
  if (_forkModal) return _forkModal;

  const { overlay, dialog, open, close } = createModal('Duplicate conversation');
  overlay.className = 'fork-modal';
  dialog.className = 'fork-modal-dialog';

  const title = document.createElement('p');
  title.className = 'fork-modal-title';
  title.textContent = 'Duplicate conversation';

  const body = document.createElement('p');
  body.className = 'fork-modal-body';
  body.textContent = 'This will create a new conversation containing all messages up to and including this one. The title will be prefixed with "copy:".';

  const actions = document.createElement('div');
  actions.className = 'fork-modal-actions';

  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn btn-secondary btn-sm';
  cancelBtn.textContent = 'Cancel';
  cancelBtn.addEventListener('click', close);

  const confirmBtn = document.createElement('button');
  confirmBtn.className = 'btn btn-primary btn-sm';
  confirmBtn.textContent = 'Duplicate';

  actions.appendChild(cancelBtn);
  actions.appendChild(confirmBtn);
  dialog.appendChild(title);
  dialog.appendChild(body);
  dialog.appendChild(actions);

  _forkModal = { overlay, open, close, confirmBtn };
  return _forkModal;
}

function showForkConfirm(messageId) {
  const modal = getForkModal();
  modal.confirmBtn.disabled = false;
  modal.confirmBtn.textContent = 'Duplicate';
  modal.confirmBtn.onclick = async () => {
    modal.confirmBtn.disabled = true;
    modal.confirmBtn.textContent = 'Duplicating…';
    try {
      await forkHandler?.(messageId);
    } finally {
      modal.close();
    }
  };
  modal.open();
}

// ── Context modal ────────────────────────────────────────────

let _ctxModal = null;

function getCtxModal() {
  if (_ctxModal) return _ctxModal;

  const { overlay, dialog, open, close } = createModal('LLM context');
  overlay.className = 'ctx-modal';
  dialog.className = 'ctx-modal-dialog';

  const head = document.createElement('div');
  head.className = 'md-modal-head';

  const eyebrow = document.createElement('span');
  eyebrow.className = 'md-modal-eyebrow';
  eyebrow.textContent = 'LLM context';

  // Reasoning the model is sent back (reasoning_content) always shows; the
  // toggle adds the rest, which is not model input but handy in an export.
  const reasoningToggle = document.createElement('label');
  reasoningToggle.className = 'ctx-reasoning-toggle';
  const reasoningBox = document.createElement('input');
  reasoningBox.type = 'checkbox';
  reasoningBox.checked = localStorage.getItem('ctxIncludeReasoning') === '1';
  reasoningBox.addEventListener('change', () => {
    localStorage.setItem('ctxIncludeReasoning', reasoningBox.checked ? '1' : '0');
    renderCtxMessages();
  });
  reasoningToggle.appendChild(reasoningBox);
  reasoningToggle.appendChild(document.createTextNode('Include reasoning'));

  const actions = document.createElement('div');
  actions.className = 'md-modal-actions';

  const copyBtn = document.createElement('button');
  copyBtn.className = 'btn btn-secondary btn-sm';
  const copyLabel = document.createElement('span');
  copyLabel.textContent = 'Copy JSON';
  copyBtn.appendChild(copyLabel);
  copyBtn.addEventListener('click', async () => {
    if (!_ctxModal?._messages) return;
    await copyToClipboard(JSON.stringify(ctxExportMessages(), null, 2));
    copyLabel.textContent = 'Copied';
    setTimeout(() => { copyLabel.textContent = 'Copy JSON'; }, 1500);
  });

  const downloadBtn = document.createElement('button');
  downloadBtn.className = 'btn btn-secondary btn-sm';
  downloadBtn.textContent = 'Download JSON';
  downloadBtn.addEventListener('click', () => {
    if (!_ctxModal?._messages) return;
    const blob = new Blob([JSON.stringify(ctxExportMessages(), null, 2)], { type: 'application/json' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = 'context.json';
    a.click();
    URL.revokeObjectURL(url);
  });

  const closeBtn = document.createElement('button');
  closeBtn.className = 'md-modal-x';
  closeBtn.setAttribute('aria-label', 'Close');
  closeBtn.innerHTML = icon('x', 14);
  closeBtn.addEventListener('click', close);

  actions.appendChild(reasoningToggle);
  actions.appendChild(copyBtn);
  actions.appendChild(downloadBtn);
  actions.appendChild(closeBtn);
  head.appendChild(eyebrow);
  head.appendChild(actions);

  const body = document.createElement('div');
  body.className = 'ctx-modal-body';

  dialog.appendChild(head);
  dialog.appendChild(body);

  _ctxModal = { overlay, open, close, body, eyebrow, reasoningBox, _messages: null, _reasoning: [] };
  return _ctxModal;
}

// ctxExportMessages returns the context messages, with each assistant turn's
// stored reasoning merged in as a "reasoning" field when the toggle is on.
// Messages whose reasoning was sent already carry it as reasoning_content.
function ctxExportMessages() {
  const modal = _ctxModal;
  if (!modal.reasoningBox.checked) return modal._messages;
  return modal._messages.map((msg, i) => {
    const reasoning = modal._reasoning[i];
    if (!reasoning || msg.reasoning_content) return msg;
    const { role, ...rest } = msg;
    return { role, reasoning, ...rest };
  });
}

function renderCtxMessages() {
  const modal = _ctxModal;
  if (!modal?._messages) return;
  const showUnsent = modal.reasoningBox.checked;
  modal.body.innerHTML = '';
  modal._messages.forEach((msg, i) => {
    const block = document.createElement('div');
    block.className = 'ctx-msg-block';

    const roleEl = document.createElement('div');
    roleEl.className = 'ctx-msg-role';
    let roleLabel = msg.role;
    if (msg.tool_call_id) roleLabel += ` (id: ${msg.tool_call_id})`;
    roleEl.textContent = roleLabel;
    block.appendChild(roleEl);

    const reasoning = modal._reasoning[i];
    if (reasoning && (msg.reasoning_content || showUnsent)) {
      const pre = document.createElement('pre');
      pre.className = 'ctx-msg-content ctx-msg-reasoning';
      pre.textContent = reasoning;
      block.appendChild(pre);
    }
    if (msg.content) {
      const pre = document.createElement('pre');
      pre.className = 'ctx-msg-content';
      pre.textContent = msg.content;
      block.appendChild(pre);
    }
    if (msg.tool_calls) {
      const pre = document.createElement('pre');
      pre.className = 'ctx-msg-content';
      pre.textContent = JSON.stringify(msg.tool_calls, null, 2);
      block.appendChild(pre);
    }
    if (!msg.content && !msg.tool_calls) {
      const pre = document.createElement('pre');
      pre.className = 'ctx-msg-content';
      pre.textContent = '';
      block.appendChild(pre);
    }

    modal.body.appendChild(block);
  });
}

async function openCtxModal(convId, msgId) {
  const modal = getCtxModal();
  modal.body.innerHTML = '<p class="ctx-modal-loading">Loading…</p>';
  modal.open();
  try {
    const { messages, reasoning, reasoning_effort: effort } = await msgApi.context(convId, msgId);
    // The level sent with the request isn't part of the messages; name it.
    modal.eyebrow.textContent = effort ? `LLM context · reasoning ${reasoningLabel(effort).toLowerCase()}` : 'LLM context';
    modal._messages = messages;
    modal._reasoning = reasoning || [];
    renderCtxMessages();
  } catch (err) {
    modal.body.innerHTML = `<p class="ctx-modal-loading">Failed to load context: ${escapeHtml(err.message)}</p>`;
  }
}

// ── Message footer ───────────────────────────────────────────

function buildFooter(msg, content) {
  const footer = document.createElement('div');
  footer.className = 'message-footer';

  if (msg.created_at) {
    const tsEl = document.createElement('div');
    tsEl.className = 'message-ts';
    tsEl.textContent = formatTime(msg.created_at);
    footer.appendChild(tsEl);
  }

  const clipBtn = document.createElement('button');
  clipBtn.className = 'foot-btn';
  clipBtn.title = 'View raw markdown';
  clipBtn.setAttribute('aria-label', 'View raw markdown');
  clipBtn.innerHTML = icon('code');
  clipBtn.addEventListener('click', () => openMdModal(content));
  footer.appendChild(clipBtn);

  if (msg.role === 'assistant' && msg.id) {
    const forkBtn = document.createElement('button');
    forkBtn.className = 'foot-btn';
    forkBtn.title = 'Duplicate conversation to this point';
    forkBtn.setAttribute('aria-label', 'Duplicate conversation to this point');
    forkBtn.innerHTML = icon('fork', 14);
    forkBtn.addEventListener('click', () => showForkConfirm(msg.id));
    footer.appendChild(forkBtn);
  }

  const convId = msg.conversation_id ?? currentConvId;
  if (msg.role === 'assistant' && msg.id && convId) {
    const ctxBtn = document.createElement('button');
    ctxBtn.className = 'foot-btn';
    ctxBtn.title = 'View LLM context';
    ctxBtn.setAttribute('aria-label', 'View LLM context');
    ctxBtn.innerHTML = icon('list', 14);
    ctxBtn.addEventListener('click', () => openCtxModal(convId, msg.id));
    footer.appendChild(ctxBtn);
  }

  if (hasStats(msg)) {
    const infoWrap = document.createElement('div');
    infoWrap.className = 'info-wrap';

    const btn = document.createElement('button');
    btn.className = 'foot-btn';
    btn.title = 'Token usage';
    btn.setAttribute('aria-label', 'Token usage');
    btn.innerHTML = icon('info', 14);

    btn.addEventListener('click', () => {
      const existing = infoWrap.querySelector('.info-pop');
      if (existing) {
        existing.remove();
        btn.classList.remove('active');
      } else {
        btn.classList.add('active');
        const openUp = btn.closest('.message') === threadEl.lastElementChild;
        const pop = buildInfoPop(msg, () => {
          pop.remove();
          btn.classList.remove('active');
        }, openUp);
        infoWrap.appendChild(pop);
      }
    });

    infoWrap.appendChild(btn);
    footer.appendChild(infoWrap);
  }

  return footer;
}

function buildInfoPop(msg, onClose, openUp = false) {
  const pop = document.createElement('div');
  pop.className = openUp ? 'info-pop up' : 'info-pop';
  pop.setAttribute('role', 'dialog');
  pop.setAttribute('aria-label', 'Token usage');

  const fmtMs = (ms) => ms >= 1000 ? (ms / 1000).toFixed(2) + ' s' : ms + ' ms';
  const tokensPerSec = (msg.total_time_ms && msg.completion_tokens)
    ? Math.round(msg.completion_tokens / (msg.total_time_ms / 1000))
    : null;

  const head = document.createElement('div');
  head.className = 'info-pop-head';
  const eyebrow = document.createElement('span');
  eyebrow.className = 'info-pop-eyebrow';
  eyebrow.textContent = 'Token usage';
  const closeBtn = document.createElement('button');
  closeBtn.className = 'info-pop-x';
  closeBtn.setAttribute('aria-label', 'Close');
  closeBtn.innerHTML = icon('x', 12);
  closeBtn.addEventListener('click', onClose);
  head.appendChild(eyebrow);
  head.appendChild(closeBtn);

  const stats = document.createElement('dl');
  stats.className = 'info-pop-stats';

  const addStat = (label, value, unit) => {
    const div = document.createElement('div');
    const dt = document.createElement('dt');
    dt.textContent = label;
    const dd = document.createElement('dd');
    dd.textContent = value;
    if (unit) {
      const span = document.createElement('span');
      span.textContent = unit;
      dd.appendChild(span);
    }
    div.appendChild(dt);
    div.appendChild(dd);
    stats.appendChild(div);
  };

  if (msg.prompt_tokens != null) addStat('Prompt', msg.prompt_tokens.toLocaleString(), 'tok');
  if (msg.cached_tokens != null && msg.cached_tokens > 0) addStat('Cached', msg.cached_tokens.toLocaleString(), 'tok');
  if (msg.completion_tokens != null) addStat('Response', msg.completion_tokens.toLocaleString(), 'tok');
  if (msg.prompt_tokens != null && msg.completion_tokens != null) addStat('Total', (msg.prompt_tokens + msg.completion_tokens).toLocaleString(), 'tok');
  if (msg.total_time_ms != null) addStat('Total time', fmtMs(msg.total_time_ms));
  if (tokensPerSec != null) addStat('Throughput', tokensPerSec, 'tok/s');

  pop.appendChild(head);
  pop.appendChild(stats);

  // Close on outside click (deferred so the opening click doesn't immediately close it)
  setTimeout(() => {
    const onDoc = (e) => {
      if (!pop.isConnected) { document.removeEventListener('mousedown', onDoc); return; }
      if (!pop.contains(e.target)) { onClose(); document.removeEventListener('mousedown', onDoc); }
    };
    document.addEventListener('mousedown', onDoc);
  }, 0);

  return pop;
}

function removeEmpty() {
  const empty = threadEl.querySelector('.thread-empty');
  if (empty) empty.remove();
}

function scrollToBottom() {
  programmaticScroll = true;
  container.scrollTop = container.scrollHeight;
  // Reset after the scroll event fires (next animation frame is sufficient).
  requestAnimationFrame(() => { programmaticScroll = false; });
}

function typingIndicatorHTML() {
  return '<div class="typing-indicator"><span></span><span></span><span></span></div>';
}
