// h builds an element. API data only ever goes in through text (textContent)
// or child strings (text nodes); nothing here parses HTML.
//
//   h('button', { class: 'btn', onclick: go, attrs: { 'aria-label': 'Go' } }, 'Go')
export function h(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props || {})) {
    if (value === undefined || value === null || value === false) continue;
    if (key === 'class') node.className = value;
    else if (key === 'text') node.textContent = value;
    else if (key === 'attrs') for (const [a, v] of Object.entries(value)) { if (v !== undefined && v !== null && v !== false) node.setAttribute(a, v === true ? '' : String(v)); }
    else if (key === 'dataset') Object.assign(node.dataset, value);
    else if (key.startsWith('on') && typeof value === 'function') node.addEventListener(key.slice(2), value);
    else node[key] = value;
  }
  append(node, children);
  return node;
}

// svg builds an SVG element: every prop is an attribute, and children are
// elements or text, as with h().
const SVG_NS = 'http://www.w3.org/2000/svg';
export function svg(tag, attrs = {}, ...children) {
  const node = document.createElementNS(SVG_NS, tag);
  for (const [a, v] of Object.entries(attrs || {})) {
    if (v !== undefined && v !== null && v !== false) node.setAttribute(a, String(v));
  }
  append(node, children);
  return node;
}

function append(node, children) {
  for (const child of children.flat(Infinity)) {
    if (child === null || child === undefined || child === false) continue;
    node.append(child instanceof Node ? child : document.createTextNode(String(child)));
  }
}

export const emoji = (e, cls = '') => h('span', { class: `emoji ${cls}`.trim(), text: e, attrs: { 'aria-hidden': 'true' } });

export function mount(root, ...children) {
  root.replaceChildren();
  append(root, children);
}

// busy disables a button while fn runs, so a double tap sends one request.
export async function busy(button, fn) {
  if (button.getAttribute('aria-busy') === 'true') return undefined;
  button.setAttribute('aria-busy', 'true');
  button.disabled = true;
  try {
    return await fn();
  } finally {
    button.removeAttribute('aria-busy');
    button.disabled = false;
  }
}

// field is a labelled input with an error line underneath.
let fieldSeq = 0;
export function field(label, input, hint) {
  fieldSeq += 1;
  const id = input.id || `f${fieldSeq}`;
  input.id = id;
  const err = h('div', { class: 'field-error', attrs: { 'aria-live': 'polite' } });
  input.setAttribute('aria-describedby', `${id}-err`);
  err.id = `${id}-err`;
  const wrap = h('div', { class: 'field' }, h('label', { text: label, attrs: { for: id } }), input, hint && h('div', { class: 'tiny muted', text: hint }), err);
  wrap.setError = (msg) => {
    err.textContent = msg || '';
    if (msg) input.setAttribute('aria-invalid', 'true'); else input.removeAttribute('aria-invalid');
  };
  return wrap;
}

export const input = (props = {}) => h('input', { class: 'input', ...props });
