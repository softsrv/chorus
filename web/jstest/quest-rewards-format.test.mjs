// Claim 2.1: the notes text a grown-up's description and reward rows make is
// already trimmed as the server trims it (Go strings.TrimSpace), reads back
// as the trimmed description and the collapsed non-empty rows, and formatting
// what was read back gives the same text (a fixed point).
//
// The enumeration is exhaustive over its stated product (10,223,650 cases) and
// takes a while: keep the loop free of allocations beyond the code under test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { formatQuestNotes, parseQuestNotes, questNotesLength } from '../app/js/util.js';

// The oracle's own whitespace list (Go's unicode.IsSpace), written out here and
// not shared with util.js. U+FEFF is not in it.
const SPACE = new Set([
  0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x20, 0x85, 0xa0, 0x1680,
  0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
  0x2028, 0x2029, 0x202f, 0x205f, 0x3000,
]);

function oracleTrim(s) {
  let a = 0;
  let b = s.length;
  while (a < b && SPACE.has(s.charCodeAt(a))) a++;
  while (b > a && SPACE.has(s.charCodeAt(b - 1))) b--;
  return s.slice(a, b);
}

// oracleRow trims a row and turns each whitespace run into one space.
function oracleRow(s) {
  const words = [];
  let word = '';
  for (let i = 0; i < s.length; i++) {
    if (SPACE.has(s.charCodeAt(i))) {
      if (word !== '') words.push(word);
      word = '';
    } else {
      word += s[i];
    }
  }
  if (word !== '') words.push(word);
  return words.join(' ');
}

const oracleRows = (rows) => rows.map(oracleRow).filter((r) => r !== '');

function codePoints(s) {
  let n = 0;
  for (const _ of s) n++; // eslint-disable-line no-unused-vars
  return n;
}

// check runs every property for one case; it returns '' or what went wrong.
// wantDesc and wantRows are the oracle's expectations for the input.
function check(desc, rows, wantDesc, wantRows) {
  const T = formatQuestNotes(desc, rows);
  if (oracleTrim(T) !== T) return 'formatted text is not trimmed';
  const back = parseQuestNotes(T);
  if (back.description !== wantDesc) return `description read back as ${JSON.stringify(back.description)}`;
  if (back.rewards.length !== wantRows.length) return `rewards read back as ${JSON.stringify(back.rewards)}`;
  for (let i = 0; i < wantRows.length; i++) {
    if (back.rewards[i] !== wantRows[i]) return `reward ${i} read back as ${JSON.stringify(back.rewards[i])}`;
  }
  if (formatQuestNotes(back.description, back.rewards) !== T) return 'format of the read-back text differs';
  if (questNotesLength(desc, rows) !== codePoints(T)) return 'questNotesLength differs from the code point count';
  return '';
}

const fail = (desc, rows, why) => `${why}: description ${JSON.stringify(desc)}, rows ${JSON.stringify(rows)}`;

// strings builds every string of 0..max fragments.
function strings(fragments, max) {
  let level = [''];
  const all = [''];
  for (let n = 1; n <= max; n++) {
    const next = [];
    for (const s of level) for (const f of fragments) next.push(s + f);
    all.push(...next);
    level = next;
  }
  return all;
}

const FRAGMENTS = ['\n', '\r', 'Rewards:', '- ', ' ', 'a', '😀'];

test('claim 2.1: exhaustive enumeration of 10,223,650 description and reward cases', { timeout: 600000 }, () => {
  const descs = strings(FRAGMENTS, 4);
  assert.equal(descs.length, 2801);
  const oneRow = strings(FRAGMENTS, 3);
  assert.equal(oneRow.length, 400);
  const twoRowPart = strings(FRAGMENTS, 2);
  const lists = [[]];
  for (const r of oneRow) lists.push([r]);
  for (const a of twoRowPart) for (const b of twoRowPart) lists.push([a, b]);
  assert.equal(lists.length, 3650);
  const wantLists = lists.map(oracleRows);

  let cases = 0;
  for (const d of descs) {
    const wantDesc = oracleTrim(d);
    for (let i = 0; i < lists.length; i++) {
      const why = check(d, lists[i], wantDesc, wantLists[i]);
      if (why !== '') assert.fail(fail(d, lists[i], why));
      cases++;
    }
  }
  assert.equal(cases, 10223650);
});

// mulberry32, seeded.
function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

test('claim 2.1: seeded fuzz of 20,000 longer cases', () => {
  const alphabet = [...FRAGMENTS, '\u0085', '\uFEFF', '\u00A0'];
  const rand = mulberry32(20240601);
  const between = (lo, hi) => lo + Math.floor(rand() * (hi - lo + 1));
  const join = (n) => {
    let s = '';
    for (let i = 0; i < n; i++) s += alphabet[between(0, alphabet.length - 1)];
    return s;
  };
  for (let n = 0; n < 20000; n++) {
    const desc = join(between(5, 12));
    const rows = [];
    for (let r = between(0, 4); r > 0; r--) rows.push(join(between(1, 6)));
    const why = check(desc, rows, oracleTrim(desc), oracleRows(rows));
    if (why !== '') assert.fail(fail(desc, rows, why));
  }
});

test('the oracle and util agree that U+FEFF is not whitespace and U+0085 is', () => {
  assert.equal(formatQuestNotes('\uFEFFa\uFEFF', []), '\uFEFFa\uFEFF');
  assert.equal(formatQuestNotes('a\u0085', []), 'a');
  assert.equal(formatQuestNotes('\u3000a\u2028', ['\u00A0b\u0085']), 'a\n\nRewards:\n- b');
});

test('formatQuestNotes writes the description then a Rewards list', () => {
  assert.equal(formatQuestNotes('Beach day', ['Ice cream', 'New towel']), 'Beach day\n\nRewards:\n- Ice cream\n- New towel');
});

test('empty and whitespace-only rows are dropped, rows are collapsed', () => {
  assert.equal(formatQuestNotes('Trip', ['', '  ', 'Pizza   night\t!', '\n']), 'Trip\n\nRewards:\n- Pizza night !');
  assert.deepEqual(parseQuestNotes('Trip\n\nRewards:\n- Pizza night !').rewards, ['Pizza night !']);
});

test('no rewards gives the description alone', () => {
  assert.equal(formatQuestNotes('  Just this  ', []), 'Just this');
  assert.equal(formatQuestNotes('Just this', ['', ' ']), 'Just this');
  assert.equal(formatQuestNotes('Just this'), 'Just this');
  assert.deepEqual(parseQuestNotes('Just this'), { description: 'Just this', rewards: [] });
});

test('an empty description with rewards starts with the Rewards line', () => {
  assert.equal(formatQuestNotes('', ['Gift']), 'Rewards:\n- Gift');
  assert.deepEqual(parseQuestNotes('Rewards:\n- Gift'), { description: '', rewards: ['Gift'] });
  assert.equal(formatQuestNotes('', []), '');
  assert.deepEqual(parseQuestNotes(''), { description: '', rewards: [] });
  assert.deepEqual(parseQuestNotes(undefined), { description: '', rewards: [] });
});

test('a Rewards: line inside the description is description', () => {
  const text = 'Before\n\nRewards:\nstill talking\n\nAfter';
  assert.deepEqual(parseQuestNotes(text), { description: text, rewards: [] });
  assert.equal(formatQuestNotes(text, []), text);
  const both = formatQuestNotes(text, ['Gift']);
  assert.deepEqual(parseQuestNotes(both), { description: text, rewards: ['Gift'] });
});

test('a description that ends like a rewards block is kept whole', () => {
  const desc = 'Plan\n\nRewards:\n- not a reward';
  const text = formatQuestNotes(desc, []);
  assert.deepEqual(parseQuestNotes(text), { description: desc, rewards: [] });
  assert.equal(formatQuestNotes(desc, ['Real']), `${desc}\n\nRewards:\n- Real`);
  assert.deepEqual(parseQuestNotes(`${desc}\n\nRewards:\n- Real`), { description: desc, rewards: ['Real'] });
});

test('emoji are kept and counted as one character each', () => {
  const text = formatQuestNotes('Party 🎉', ['🍕 Pizza']);
  assert.equal(text, 'Party 🎉\n\nRewards:\n- 🍕 Pizza');
  assert.deepEqual(parseQuestNotes(text), { description: 'Party 🎉', rewards: ['🍕 Pizza'] });
  assert.equal(questNotesLength('🎉', []), 1);
  assert.equal(questNotesLength('🎉', ['🍕']), '🎉\n\nRewards:\n- 🍕'.length - 2);
});

test('CRLF inside the description survives, and CRLF rows split like LF', () => {
  const desc = 'Line one\r\nLine two';
  const text = formatQuestNotes(desc, ['Gift']);
  assert.equal(parseQuestNotes(text).description, desc);
  assert.deepEqual(parseQuestNotes('Hi\r\n\r\nRewards:\r\n- A\r\n- B\r\n'), { description: 'Hi', rewards: ['A', 'B'] });
  assert.deepEqual(parseQuestNotes('Hi\r\rRewards:\r- A'), { description: 'Hi', rewards: ['A'] });
});

test('a trailing U+0085 is trimmed as the server trims it', () => {
  const text = formatQuestNotes('Do it\u0085', ['Gift\u0085']);
  assert.equal(text, 'Do it\n\nRewards:\n- Gift');
  assert.deepEqual(parseQuestNotes('Do it\n\nRewards:\n- Gift\u0085'), { description: 'Do it', rewards: ['Gift'] });
});

test('questNotesLength counts the formatted text in code points', () => {
  assert.equal(questNotesLength('abc', []), 3);
  assert.equal(questNotesLength('  abc  ', []), 3);
  assert.equal(questNotesLength('abc', ['d']), 'abc\n\nRewards:\n- d'.length);
  assert.equal(questNotesLength('', []), 0);
});
