// Educational tools: the grown-ups corner's "Educational tools" tab
// (#/grownups/tools).
//
// Word of the Day: turn it on for picked kids. Each gets a daily quest of
// their own whose word suits their age; the server picks the word and keeps
// the quests (PUT /word-of-the-day), so this card only edits the settings.
//
// Math worksheet: pick the kinds of problems and a number range for each,
// make two pages of problems (worksheet.js), look them over and print them.
// It runs entirely in the browser: no API calls.
import { ApiError } from './api.js';
import { LIMITS } from './contract.gen.js';
import { busy, emoji, field, h, input, mount } from './dom.js';
import { avatar, confirmSheet, errorText, toast } from './ui.js';
import { store } from './store.js';
import { OPERATIONS, PAGES, PER_PAGE, defaultSettings, generate, pages, symbolFor, validateSettings } from './worksheet.js';
import { grownupsRoute } from './nav.js';

const OP_EMOJI = { add: '➕', sub: '➖', mul: '✖️', div: '➗' };

// toolsTab draws the tab. ctx is the grown-ups corner's: admin sends a
// request with the admin PIN, hpath builds a household path.
export async function toolsTab(ctx) {
  // Birthdays say who can have a word; if they fail to load, every kid can
  // be picked and the server's answer names anyone without one.
  const [settings, bdays] = await Promise.all([
    ctx.admin('GET', ctx.hpath('/word-of-the-day')),
    ctx.admin('GET', ctx.hpath('/family-members/birthdays'))
      .then((res) => new Map((res.items || []).map((b) => [b.member_id, b])), () => null),
  ]);
  return h('div', { class: 'stack-l' }, wordOfTheDayTool(ctx, settings, bdays), worksheetTool());
}

// ── Word of the Day ───────────────────────────────────────────────────────

function wordOfTheDayTool(ctx, saved, bdays) {
  const onBox = h('input', { type: 'checkbox', checked: saved.enabled });
  const toggle = h('label', { class: 'check' }, onBox, 'Turn on Word of the Day');

  const hasAge = (id) => !bdays || Boolean(bdays.get(id)?.birthday) || bdays.get(id)?.word_age != null;
  // A saved pick who has since lost both age sources is dropped, never
  // shown as picked or sent again.
  const picked = new Set((saved.member_ids || []).filter(hasAge));
  // ageHint names the age a kid's words come from: the word age when set,
  // else the real age.
  const ageHint = (b) => (b?.word_age != null ? `word age ${b.word_age}` : b?.age != null ? `age ${b.age}` : '');
  const picks = store.members.map((m) => {
    const ok = hasAge(m.id);
    const b = h('button', {
      class: 'pick', type: 'button', disabled: !ok,
      attrs: { 'aria-pressed': String(picked.has(m.id)) },
    }, avatar(m, 's'), h('span', { text: m.name }),
    h('span', { class: 'tiny muted', text: ok ? ageHint(bdays?.get(m.id)) : 'needs a birthday or word age' }),
    h('span', { class: 'pick-tick', text: '✓', attrs: { 'aria-hidden': 'true' } }));
    b.addEventListener('click', () => {
      if (!ok) return;
      if (picked.has(m.id)) picked.delete(m.id); else picked.add(m.id);
      b.setAttribute('aria-pressed', String(picked.has(m.id)));
      kids.setError('');
    });
    return b;
  });
  const missing = store.members.filter((m) => !hasAge(m.id));
  const kidsErr = h('div', { class: 'field-error', attrs: { 'aria-live': 'polite' } });
  const kids = h('div', { class: 'field', attrs: { role: 'group', 'aria-label': 'Who gets a word' } },
    h('span', { class: 'field-label', text: 'Who gets a word' }),
    picks.length ? h('div', { class: 'pick-list' }, picks) : h('p', { class: 'muted', text: 'Add your kids in the Family tab first.' }),
    h('div', { class: 'tiny muted', text: 'Each kid gets their own daily quest with a word picked for their age.' }),
    missing.length > 0 && h('div', { class: 'tiny muted' },
      `Add a birthday or word age for ${missing.map((m) => m.name).join(', ')} in the `, h('a', { href: grownupsRoute('family'), text: 'Family tab' }), ' to include them.'),
    kidsErr);
  kids.setError = (msg) => { kidsErr.textContent = msg || ''; };

  const points = field('Stars', input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_WORD_OF_THE_DAY_POINTS, step: 1, value: String(saved.enabled ? saved.points : 5) }));
  const streak = field('Streak bonus', input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_WORD_OF_THE_DAY_STREAK_BONUS, step: 1, value: String(saved.enabled ? saved.streak_bonus : 2) }), 'Extra stars from the 3rd day in a row.');
  const options = h('div', { class: 'stack' }, kids, h('div', { class: 'grid-2' }, points, streak));
  const sync = () => options.classList.toggle('hidden', !onBox.checked);
  onBox.addEventListener('change', sync);
  sync();

  const save = h('button', { class: 'btn btn-grape', type: 'submit', text: 'Save' });
  const form = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => { e.preventDefault(); busy(save, send); } },
    toggle, options, h('div', { class: 'row wrap' }, save));

  async function send() {
    [kids, points, streak].forEach((f) => f.setError(''));
    const on = onBox.checked;
    const num = (f) => Number(f.querySelector('input').value);
    if (on && picked.size === 0) { kids.setError('Pick at least one kid.'); return; }
    if (!on && saved.enabled) {
      const ok = await confirmSheet({
        title: 'Turn off Word of the Day?',
        message: 'Each kid’s Word of the Day quest goes away, with its streak and any word still waiting to be checked.',
        yes: 'Turn off',
        danger: true,
      });
      if (!ok) return;
    }
    const body = on
      ? { enabled: true, member_ids: [...picked], points: num(points), streak_bonus: num(streak) }
      : { enabled: false };
    try {
      await ctx.admin('PUT', ctx.hpath('/word-of-the-day'), body);
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        const fields = { member_ids: kids, points, streak_bonus: streak };
        let shown = false;
        for (const [k, msg] of Object.entries(err.fields)) if (fields[k]) { fields[k].setError(msg); shown = true; }
        if (!shown) toast(errorText(err), 'error');
      } else toast(errorText(err), 'error');
      return;
    }
    toast(on ? '📖 Word of the Day is on!' : 'Word of the Day is off.', 'good');
    ctx.rerender();
  }

  return h('section', { class: 'card stack' },
    h('h2', { class: 'card-title' }, emoji('📖'), 'Word of the Day'),
    h('p', { class: 'muted', text: 'Every day each picked kid can take a quest with a new word, its part of speech and what it means. To finish it, they use the word in a sentence with a grown-up. Words are picked for each kid’s age.' }),
    form);
}

// ── Math worksheet ────────────────────────────────────────────────────────

// worksheetState is the tool's form and last problems, kept in the store so
// leaving the tab and coming back keeps them until sign-out.
function worksheetState() {
  if (!store.worksheet) {
    const settings = defaultSettings();
    settings[0].on = true;
    store.worksheet = { settings, title: 'Math practice', answerKey: false, problems: null };
  }
  return store.worksheet;
}

function worksheetTool() {
  const state = worksheetState();
  const general = h('div', { class: 'field-error', attrs: { 'aria-live': 'polite' } });

  const rows = state.settings.map((s) => {
    const op = OPERATIONS.find((o) => o.id === s.id);
    const box = h('input', { type: 'checkbox', checked: s.on });
    const minIn = input({ type: 'number', inputMode: 'numeric', min: 0, step: 1, value: String(s.min), attrs: { 'aria-label': `${op.name}: lowest number` } });
    const maxIn = input({ type: 'number', inputMode: 'numeric', min: 0, step: 1, value: String(s.max), attrs: { 'aria-label': `${op.name}: highest number` } });
    const err = h('div', { class: 'field-error', attrs: { 'aria-live': 'polite' } });
    const row = h('div', { class: 'ws-op' },
      h('label', { class: 'check' }, box, emoji(OP_EMOJI[s.id]), op.name),
      h('div', { class: 'ws-range' }, h('span', { class: 'muted', text: 'Numbers' }), minIn, h('span', { class: 'muted', text: 'to' }), maxIn),
      err);
    const sync = () => {
      row.classList.toggle('off', !box.checked);
      minIn.disabled = !box.checked;
      maxIn.disabled = !box.checked;
    };
    box.addEventListener('change', () => { sync(); general.textContent = ''; });
    sync();
    return {
      id: s.id,
      row,
      read: () => ({ id: s.id, on: box.checked, min: minIn.value, max: maxIn.value }),
      setError: (msg) => {
        err.textContent = msg || '';
        for (const el of [minIn, maxIn]) {
          if (msg) el.setAttribute('aria-invalid', 'true'); else el.removeAttribute('aria-invalid');
        }
      },
    };
  });

  const titleIn = input({ value: state.title, maxLength: 60, placeholder: 'Math practice' });
  const title = field('Title on the sheet', titleIn);
  const keyBox = h('input', { type: 'checkbox', checked: state.answerKey });
  const keyToggle = h('label', { class: 'check' }, keyBox, 'Add an answer key page (for grown-ups)');

  const preview = h('div', { class: 'stack' });
  const make = h('button', { class: 'btn btn-grape', type: 'submit' }, emoji('✨'), state.problems ? 'Make new problems' : 'Make worksheet');

  const readForm = () => {
    state.settings = rows.map((r) => r.read());
    state.title = titleIn.value.trim();
    state.answerKey = keyBox.checked;
  };

  // drawPreview shows the current problems as paper pages with a print button.
  const drawPreview = () => {
    if (!state.problems) { mount(preview); return; }
    const print = h('button', { class: 'btn btn-mint', type: 'button', onclick: () => printSheets(state) }, emoji('🖨️'), 'Print');
    mount(preview,
      h('div', { class: 'row wrap' },
        h('h2', { class: 'ws-preview-title', text: 'Preview' }),
        h('span', { class: 'spacer' }),
        print),
      h('div', { class: 'ws-sheets' }, sheetPages(state)));
  };

  const form = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => {
    e.preventDefault();
    readForm();
    const { errors, ops } = validateSettings(state.settings);
    general.textContent = errors.general || '';
    rows.forEach((r) => r.setError(errors[r.id]));
    if (Object.keys(errors).length) return;
    state.problems = generate(ops);
    make.replaceChildren(emoji('✨'), 'Make new problems');
    drawPreview();
    preview.scrollIntoView({ behavior: 'smooth', block: 'start' });
  } },
  h('div', { class: 'stack' }, rows.map((r) => r.row)),
  general,
  h('div', { class: 'grid-2' }, title, h('div', { class: 'ws-key-toggle' }, keyToggle)),
  h('div', { class: 'row wrap' }, make));

  // A changed title or answer-key choice shows on the current problems
  // without making new ones.
  titleIn.addEventListener('input', () => { readForm(); if (state.problems) drawPreview(); });
  keyBox.addEventListener('change', () => { readForm(); if (state.problems) drawPreview(); });
  drawPreview();

  return h('div', { class: 'stack-l' },
    h('section', { class: 'card stack' },
      h('h2', { class: 'card-title' }, emoji('🧮'), 'Math worksheet'),
      h('p', { class: 'muted', text: `${PAGES} pages, ${PER_PAGE} problems each. Pick one or more kinds of problems and the numbers to use; the problems are shared evenly between them. Subtraction answers are never negative, and division always comes out even.` }),
      form),
    h('section', { class: 'stack', attrs: { 'aria-label': 'Worksheet preview' } }, preview));
}

// ── The printed sheets ────────────────────────────────────────────────────

// sheetPages builds the worksheet pages (and the answer key, if chosen).
function sheetPages(state) {
  const title = state.title || 'Math practice';
  const split = pages(state.problems);
  const out = split.map((probs, p) => h('section', { class: 'ws-page' },
    h('header', { class: 'ws-head' },
      h('h2', { text: title }),
      h('div', { class: 'ws-meta' },
        h('span', { class: 'ws-blank' }, 'Name'), h('span', { class: 'ws-blank short' }, 'Date'))),
    h('div', { class: 'ws-grid' }, probs.map((q) => problemEl(q))),
    h('footer', { class: 'ws-foot' },
      h('span', { text: `Page ${p + 1} of ${split.length}` }),
      h('span', { text: `Score: ______ / ${probs.length}` }))));
  if (state.answerKey) {
    // The problems are not numbered, so the key copies each page's grid:
    // an answer sits where its problem does.
    out.push(h('section', { class: 'ws-page ws-key' },
      h('header', { class: 'ws-head' }, h('h2', { text: `Answer key · ${title}` })),
      split.map((probs, p) => h('div', { class: 'ws-key-page' },
        h('h3', { text: `Page ${p + 1}` }),
        h('div', { class: 'ws-key-grid' }, probs.map((q) => h('div', { class: 'ws-key-cell' },
          h('span', { class: 'ws-key-q', text: `${q.a} ${symbolFor(q.op)} ${q.b} =` }),
          h('strong', { text: String(q.answer) }))))))));
  }
  return out;
}

// problemEl draws one problem: stacked for + − ×, a long-division bracket
// for ÷, with blank space underneath for working it out.
function problemEl(q) {
  const label = `${q.a} ${symbolFor(q.op)} ${q.b}`;
  const body = q.op === 'div'
    ? h('div', { class: 'ws-ldiv' }, h('span', { class: 'ws-divisor', text: String(q.b) }), h('span', { class: 'ws-dividend', text: String(q.a) }))
    : h('div', { class: 'ws-vert' },
      h('span', { text: String(q.a) }),
      h('span', { class: 'ws-bottom' }, h('span', { class: 'ws-sym', text: symbolFor(q.op) }), String(q.b)));
  return h('div', { class: 'ws-prob', attrs: { 'aria-label': label } }, body);
}

// printSheets prints only the worksheet: it puts a copy of the pages in a
// print-only container and hides the rest of the page while printing.
function printSheets(state) {
  document.querySelector('.print-root')?.remove();
  const root = h('div', { class: 'print-root' }, sheetPages(state));
  document.body.append(root);
  document.body.classList.add('printing');
  const done = () => {
    root.remove();
    document.body.classList.remove('printing');
  };
  window.addEventListener('afterprint', done, { once: true });
  window.print();
}
