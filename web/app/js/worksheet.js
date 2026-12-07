// Math worksheet generator for the grown-ups corner's educational tools.
// Pure functions only (no DOM), so web/jstest/worksheet.test.mjs can run them
// under Node.
//
// A worksheet is PAGES pages of PER_PAGE problems. The chosen operations
// share the problems as evenly as possible, and every number a problem shows
// is inside that operation's min–max range:
//
//   addition, multiplication   both numbers in range
//   subtraction                both numbers in range, the answer always > 0
//   division                   dividend and divisor in range, no remainder

export const PAGES = 2;
export const PER_PAGE = 25;
export const TOTAL = PAGES * PER_PAGE;
export const MAX_NUMBER = 9999;

export const OPERATIONS = [
  { id: 'add', name: 'Addition', symbol: '+', min: 1, max: 19 },
  { id: 'sub', name: 'Subtraction', symbol: '−', min: 1, max: 12 },
  { id: 'mul', name: 'Multiplication', symbol: '×', min: 1, max: 12 },
  { id: 'div', name: 'Division', symbol: '÷', min: 1, max: 100 },
];

const opById = new Map(OPERATIONS.map((o) => [o.id, o]));

// defaultSettings is every operation off, with its suggested range.
export function defaultSettings() {
  return OPERATIONS.map((o) => ({ id: o.id, on: false, min: o.min, max: o.max }));
}

// parseWhole reads a form value as a whole number, or null.
export function parseWhole(value) {
  const s = String(value ?? '').trim();
  if (!/^\d{1,6}$/.test(s)) return null;
  return Number(s);
}

// validateSettings checks the form's settings. It returns
// { errors: { general?, [opId]? }, ops: [{ id, min, max }] } where ops are the
// chosen operations, ready for generate when errors is empty.
export function validateSettings(settings) {
  const errors = {};
  const ops = [];
  for (const s of settings) {
    if (!s.on) continue;
    const min = parseWhole(s.min);
    const max = parseWhole(s.max);
    if (min === null || max === null) errors[s.id] = 'Use whole numbers, 0 or more.';
    else if (max > MAX_NUMBER) errors[s.id] = `Keep numbers at ${MAX_NUMBER} or less.`;
    else if (min > max) errors[s.id] = 'The lowest number can’t be bigger than the highest.';
    else if (s.id === 'sub' && min === max) errors[s.id] = 'Subtraction needs two different numbers, so the highest must be bigger than the lowest.';
    else if (s.id === 'div' && max < 1) errors[s.id] = 'Division needs a number above 0 to divide by.';
    else ops.push({ id: s.id, min, max });
  }
  if (!settings.some((s) => s.on)) errors.general = 'Pick at least one kind of problem.';
  return { errors, ops };
}

// shareCounts splits total problems across n operations as evenly as
// possible: the first total % n operations get one extra.
export function shareCounts(total, n) {
  const base = Math.floor(total / n);
  return Array.from({ length: n }, (_, i) => base + (i < total % n ? 1 : 0));
}

const randInt = (rng, min, max) => min + Math.floor(rng() * (max - min + 1));

function shuffle(list, rng) {
  const a = list.slice();
  for (let i = a.length - 1; i > 0; i -= 1) {
    const j = Math.floor(rng() * (i + 1));
    [a[i], a[j]] = [a[j], a[i]];
  }
  return a;
}

// divisionPairs lists every [dividend, divisor] in range with no remainder.
// When the range allows it, it leaves out the giveaways (÷ 1, a number
// divided by itself, and 0 ÷ anything).
export function divisionPairs(min, max) {
  const all = [];
  for (let d = Math.max(1, min); d <= max; d += 1) {
    for (let n = Math.ceil(min / d) * d; n <= max; n += d) all.push([n, d]);
  }
  const real = all.filter(([n, d]) => d !== 1 && n !== d && n !== 0);
  return real.length ? real : all;
}

// drawer returns a function that makes one random problem of an operation.
function drawer(op, rng) {
  const { id, min, max } = op;
  if (id === 'add') return () => { const a = randInt(rng, min, max); const b = randInt(rng, min, max); return { op: id, a, b, answer: a + b }; };
  if (id === 'mul') return () => { const a = randInt(rng, min, max); const b = randInt(rng, min, max); return { op: id, a, b, answer: a * b }; };
  if (id === 'sub') {
    // Two different numbers, bigger one first, so the answer is positive.
    return () => {
      const x = randInt(rng, min, max);
      let y = randInt(rng, min, max - 1);
      if (y >= x) y += 1;
      const a = Math.max(x, y);
      const b = Math.min(x, y);
      return { op: id, a, b, answer: a - b };
    };
  }
  const pairs = divisionPairs(min, max);
  return () => { const [a, b] = pairs[Math.floor(rng() * pairs.length)]; return { op: id, a, b, answer: a / b }; };
}

// generate makes TOTAL problems for the chosen operations ({ id, min, max }),
// shared evenly and shuffled together. It avoids repeating a problem while
// the range still has unused ones. rng is Math.random by default; tests pass
// a seeded one.
export function generate(ops, rng = Math.random) {
  if (!ops.length) return [];
  const counts = shareCounts(TOTAL, ops.length);
  const problems = [];
  ops.forEach((op, i) => {
    if (!opById.has(op.id)) return;
    const draw = drawer(op, rng);
    const seen = new Set();
    for (let k = 0; k < counts[i]; k += 1) {
      let p = draw();
      for (let tries = 0; tries < 40 && seen.has(`${p.a},${p.b}`); tries += 1) p = draw();
      seen.add(`${p.a},${p.b}`);
      problems.push(p);
    }
  });
  return shuffle(problems, rng);
}

// pages splits problems into pages of PER_PAGE.
export function pages(problems) {
  const out = [];
  for (let i = 0; i < problems.length; i += PER_PAGE) out.push(problems.slice(i, i + PER_PAGE));
  return out;
}

export const symbolFor = (id) => opById.get(id)?.symbol || '?';

// seededRng is a small deterministic generator (mulberry32) for tests.
export function seededRng(seed) {
  let t = seed >>> 0;
  return () => {
    t = (t + 0x6d2b79f5) >>> 0;
    let r = Math.imul(t ^ (t >>> 15), 1 | t);
    r = (r + Math.imul(r ^ (r >>> 7), 61 | r)) ^ r;
    return ((r ^ (r >>> 14)) >>> 0) / 4294967296;
  };
}
