import { h, emoji, field, input } from './dom.js';
import { confirmWord, confirmWordMatches, lookFor } from './util.js';
import { ROUTES } from './nav.js';
import { LIMITS } from './contract.gen.js';

const reducedMotion = () => window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;

// ── Toasts ────────────────────────────────────────────────────────────────
export function toast(message, kind = '') {
  const root = document.getElementById('toasts');
  const t = h('div', { class: `toast ${kind}`.trim(), text: message });
  root.append(t);
  setTimeout(() => {
    t.classList.add('out');
    t.addEventListener('animationend', () => t.remove(), { once: true });
    setTimeout(() => t.remove(), 600);
  }, kind === 'error' ? 4200 : 2800);
}

export function errorText(err, fallback = 'Something went wrong. Please try again.') {
  if (!err) return fallback;
  if (err.status === 0) return err.message;
  if (err.status === 429) return 'Whoa, too fast! Take a breath and try again in a bit.';
  if (err.status >= 500) return 'QuestParty had a hiccup. Please try again.';
  return err.message || fallback;
}

// ── Avatars ───────────────────────────────────────────────────────────────
export function look(member) {
  // The member's saved avatar, else the default derived from their id: the
  // same on every device.
  return lookFor(member.id, member.avatar);
}

export function avatar(member, size = '', extra = '') {
  const l = look(member);
  return h('span', { class: `avatar ${size} theme-${l.color} ${extra}`.trim(), attrs: { 'aria-hidden': 'true' } }, h('span', { class: 'emoji', text: l.buddy }));
}

// ── Sheets (modal dialogs) ────────────────────────────────────────────────
// sheet opens a <dialog> with a title, a body and optional actions. It
// returns { close, panel, dialog }. Esc and a tap outside close it; onClose
// runs once, however it closed.
export function sheet({ title, body, actions = [], theme = '', onClose, label }) {
  const panel = h('div', { class: 'sheet-panel' });
  const dialog = h('dialog', { class: `sheet ${theme}`.trim(), attrs: { 'aria-label': label || title || 'Dialog' } }, panel);
  let closed = false;
  const close = () => {
    if (closed) return;
    closed = true;
    if (reducedMotion()) { finish(); return; }
    dialog.classList.add('closing');
    setTimeout(finish, 200);
  };
  const finish = () => {
    if (dialog.open) dialog.close();
    dialog.remove();
    onClose?.();
  };
  if (title) {
    panel.append(h('div', { class: 'sheet-head' },
      h('h2', { text: title }),
      h('button', { class: 'btn btn-ghost btn-icon', onclick: close, attrs: { 'aria-label': 'Close' } }, '✕')));
  }
  if (body) panel.append(body);
  if (actions.length) panel.append(h('div', { class: 'sheet-actions' }, actions));
  dialog.addEventListener('cancel', (e) => { e.preventDefault(); close(); });
  dialog.addEventListener('click', (e) => { if (e.target === dialog) close(); });
  document.body.append(dialog);
  dialog.showModal();
  return { close, panel, dialog };
}

// confirmSheet asks a yes/no question; resolves true on yes.
export function confirmSheet({ title, message, yes = 'Yes', no = 'Cancel', danger = false, theme = '' }) {
  return new Promise((resolve) => {
    let answer = false;
    const s = sheet({
      title,
      theme,
      body: message ? h('p', { class: 'muted', text: message }) : null,
      actions: [
        h('button', { class: 'btn btn-soft', onclick: () => s.close(), text: no }),
        h('button', { class: `btn ${danger ? 'btn-coral' : 'btn-grape'}`, onclick: () => { answer = true; s.close(); }, text: yes }),
      ],
      onClose: () => resolve(answer),
    });
  });
}

// confirmNameSheet guards a step that cannot be undone: the grown-up types
// the kid's first name (confirmWord) by hand (pasting and dropping text are refused) before
// the danger button wakes up. Resolves true on yes.
export function confirmNameSheet({ title, message, name, yes = 'Remove' }) {
  return new Promise((resolve) => {
    let answer = false;
    const want = confirmWord(name);
    const box = input({ autocomplete: 'off', spellcheck: false, attrs: { autocapitalize: 'off', autocorrect: 'off' } });
    const typed = field(`Type “${want}” to confirm`, box, 'Type it in yourself, so a stray tap can’t remove anyone.');
    const ok = h('button', { class: 'btn btn-coral', type: 'submit', text: yes, disabled: true });
    const sync = () => { ok.disabled = !confirmWordMatches(box.value, name); };
    const refuse = (e) => { e.preventDefault(); typed.setError('Please type the name instead of pasting it.'); };
    box.addEventListener('input', () => { typed.setError(''); sync(); });
    box.addEventListener('paste', refuse);
    box.addEventListener('drop', refuse);
    const form = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => {
      e.preventDefault();
      if (!confirmWordMatches(box.value, name)) { typed.setError(`That isn’t “${want}”.`); return; }
      answer = true;
      s.close();
    } },
    message && h('p', { class: 'muted', text: message }),
    typed,
    h('div', { class: 'sheet-actions' }, h('button', { class: 'btn btn-soft', type: 'button', text: 'Cancel', onclick: () => s.close() }), ok));
    const s = sheet({ title, body: form, onClose: () => resolve(answer) });
    box.focus();
  });
}

// ── PIN pad ───────────────────────────────────────────────────────────────
// pinPad asks for a PIN with big kid-friendly keys. check(pin)
// resolves true to accept, or a string to show and ask again. Resolves the
// accepted PIN, or null when cancelled.
export function pinPad({ title, subtitle, hero, theme = '', check }) {
  return new Promise((resolve) => {
    let pin = '';
    let result = null;
    let checking = false;
    const dots = h('div', { class: 'pin-dots', attrs: { 'aria-hidden': 'true' } }, Array.from({ length: LIMITS.PIN_DIGITS }, () => h('span')));
    const live = h('div', { class: 'sr-only', attrs: { 'aria-live': 'polite' } });
    const msg = h('div', { class: 'pin-msg', attrs: { role: 'alert' } });
    const draw = () => {
      [...dots.children].forEach((d, i) => d.classList.toggle('on', i < pin.length));
      live.textContent = `${pin.length} of ${LIMITS.PIN_DIGITS} digits`;
    };
    const fail = (text) => {
      msg.textContent = text;
      dots.classList.remove('shake');
      void dots.offsetWidth; // restart the animation
      dots.classList.add('shake');
      navigator.vibrate?.(120);
      pin = '';
      draw();
    };
    const press = async (d) => {
      if (checking || pin.length >= LIMITS.PIN_DIGITS) return;
      pin += d;
      msg.textContent = '';
      draw();
      if (pin.length < LIMITS.PIN_DIGITS) return;
      checking = true;
      try {
        const ok = await check(pin);
        if (ok === true) { result = pin; s.close(); return; }
        fail(typeof ok === 'string' ? ok : 'Hmm, that’s not it. Try again!');
      } catch (err) {
        fail(errorText(err));
      } finally {
        checking = false;
      }
    };
    const back = () => { if (!checking) { pin = pin.slice(0, -1); draw(); } };
    const key = (d) => h('button', { type: 'button', text: d, onclick: () => press(d), attrs: { 'aria-label': d } });
    const keys = h('div', { class: 'pin-keys' },
      ['1', '2', '3', '4', '5', '6', '7', '8', '9'].map(key),
      h('button', { type: 'button', class: 'ghost', text: 'Cancel', onclick: () => s.close() }),
      key('0'),
      h('button', { type: 'button', class: 'ghost', text: '⌫', onclick: back, attrs: { 'aria-label': 'Delete' } }));
    const onKey = (e) => {
      if (/^[0-9]$/.test(e.key)) { e.preventDefault(); press(e.key); } else if (e.key === 'Backspace') { e.preventDefault(); back(); }
    };
    const body = h('div', { class: 'pin' }, hero, h('h2', { text: title }), subtitle && h('p', { class: 'muted', text: subtitle }), dots, live, msg, keys);
    const s = sheet({ body, theme, label: title, onClose: () => { document.removeEventListener('keydown', onKey); resolve(result); } });
    document.addEventListener('keydown', onKey);
    draw();
  });
}

// ── Celebrations ──────────────────────────────────────────────────────────
const CONFETTI_COLORS = ['#ff6f61', '#ffc93d', '#2fcf95', '#4cb8ff', '#8b6cff', '#ff7eb6'];

export function confetti({ count = 140, originY = 0.35 } = {}) {
  if (reducedMotion()) return;
  const canvas = document.getElementById('confetti');
  const ctx = canvas.getContext('2d');
  const dpr = window.devicePixelRatio || 1;
  const W = window.innerWidth;
  const H = window.innerHeight;
  canvas.width = W * dpr;
  canvas.height = H * dpr;
  ctx.scale(dpr, dpr);
  const parts = Array.from({ length: count }, () => {
    const angle = -Math.PI / 2 + (Math.random() - 0.5) * Math.PI * 1.1;
    const speed = 7 + Math.random() * 10;
    return {
      x: W / 2 + (Math.random() - 0.5) * W * 0.25,
      y: H * originY,
      vx: Math.cos(angle) * speed,
      vy: Math.sin(angle) * speed,
      r: 5 + Math.random() * 6,
      rot: Math.random() * Math.PI,
      vr: (Math.random() - 0.5) * 0.35,
      color: CONFETTI_COLORS[Math.floor(Math.random() * CONFETTI_COLORS.length)],
      shape: Math.random() < 0.3 ? 'star' : Math.random() < 0.5 ? 'circle' : 'rect',
    };
  });
  const start = performance.now();
  const star = (r) => {
    ctx.beginPath();
    for (let i = 0; i < 10; i += 1) {
      const rr = i % 2 ? r * 0.45 : r;
      const a = (i * Math.PI) / 5 - Math.PI / 2;
      ctx.lineTo(Math.cos(a) * rr, Math.sin(a) * rr);
    }
    ctx.closePath();
    ctx.fill();
  };
  const frame = (now) => {
    const t = now - start;
    ctx.clearRect(0, 0, W, H);
    for (const p of parts) {
      p.vy += 0.28;
      p.vx *= 0.99;
      p.x += p.vx;
      p.y += p.vy;
      p.rot += p.vr;
      ctx.save();
      ctx.globalAlpha = Math.max(0, 1 - t / 3200);
      ctx.translate(p.x, p.y);
      ctx.rotate(p.rot);
      ctx.fillStyle = p.color;
      if (p.shape === 'star') star(p.r * 1.3);
      else if (p.shape === 'circle') { ctx.beginPath(); ctx.arc(0, 0, p.r * 0.6, 0, Math.PI * 2); ctx.fill(); } else ctx.fillRect(-p.r / 2, -p.r / 4, p.r, p.r / 2);
      ctx.restore();
    }
    if (t < 3200) requestAnimationFrame(frame);
    else ctx.clearRect(0, 0, W, H);
  };
  requestAnimationFrame(frame);
}

// celebrate pops a big cheer card over the page, with confetti.
export function celebrate({ icon = '🎉', title = 'Woohoo!', text = '', theme = '' }) {
  confetti();
  navigator.vibrate?.([30, 40, 60]);
  const card = h('div', { class: 'cheer-card' }, emoji(icon), h('h2', { text: title }), text && h('p', { text }));
  const layer = h('div', { class: `cheer ${theme}`.trim(), attrs: { role: 'status' } }, card);
  document.body.append(layer);
  setTimeout(() => layer.remove(), reducedMotion() ? 1800 : 2500);
}

// ── Small pieces ──────────────────────────────────────────────────────────
export function loading(text = 'Getting things ready…') {
  return h('div', { class: 'loading' }, h('div', { class: 'bouncer', attrs: { 'aria-hidden': 'true' } }, h('span'), h('span'), h('span'), h('span')), h('div', { text }));
}

export function empty(icon, title, text, action) {
  return h('div', { class: 'empty' }, emoji(icon), h('strong', { text: title }), text && h('p', { text }), action);
}

export function brand() {
  return h('a', { class: 'brand', href: ROUTES.landing, attrs: { 'aria-label': 'QuestParty home' } }, h('span', { class: 'brand-mark' }, emoji('⭐')), 'QuestParty');
}

export function sectionHead(title, count, extra) {
  return h('div', { class: 'section-head' }, h('h2', { text: title }), count !== undefined && count !== null && h('span', { class: 'count', text: String(count) }), h('span', { class: 'spacer' }), extra);
}
