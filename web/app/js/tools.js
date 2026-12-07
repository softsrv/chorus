// Educational tools: the grown-ups corner's "Educational tools" tab
// (#/grownups/tools). Everything here runs in the browser: no API calls.
//
// Math worksheet: pick the kinds of problems and a number range for each,
// make two pages of problems (worksheet.js), look them over and print them.
import { emoji, field, h, input, mount } from './dom.js';
import { store } from './store.js';
import { OPERATIONS, PAGES, PER_PAGE, defaultSettings, generate, pages, symbolFor, validateSettings } from './worksheet.js';

const OP_EMOJI = { add: '➕', sub: '➖', mul: '✖️', div: '➗' };

export function toolsTab() {
  return h('div', { class: 'stack-l' }, worksheetTool());
}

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
