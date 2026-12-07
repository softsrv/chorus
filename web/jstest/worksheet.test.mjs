import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  PER_PAGE, TOTAL, defaultSettings, divisionPairs, generate, pages, parseWhole, seededRng, shareCounts, validateSettings,
} from '../app/js/worksheet.js';

const settingsWith = (over) => defaultSettings().map((s) => ({ ...s, ...(over[s.id] || {}) }));
const byOp = (problems) => problems.reduce((acc, p) => ({ ...acc, [p.op]: (acc[p.op] || 0) + 1 }), {});

test('a worksheet is two pages of 25 problems', () => {
  const problems = generate([{ id: 'add', min: 1, max: 19 }], seededRng(1));
  assert.equal(problems.length, TOTAL);
  const split = pages(problems);
  assert.equal(split.length, 2);
  for (const page of split) assert.equal(page.length, PER_PAGE);
});

test('shareCounts splits problems as evenly as possible', () => {
  assert.deepEqual(shareCounts(50, 1), [50]);
  assert.deepEqual(shareCounts(50, 2), [25, 25]);
  assert.deepEqual(shareCounts(50, 3), [17, 17, 16]);
  assert.deepEqual(shareCounts(50, 4), [13, 13, 12, 12]);
});

test('the chosen operations share the problems evenly', () => {
  const ops = [{ id: 'add', min: 1, max: 19 }, { id: 'sub', min: 1, max: 12 }, { id: 'mul', min: 1, max: 12 }, { id: 'div', min: 1, max: 100 }];
  const counts = byOp(generate(ops, seededRng(2)));
  assert.deepEqual(Object.values(counts).sort(), [12, 12, 13, 13]);
  assert.deepEqual(Object.keys(counts).sort(), ['add', 'div', 'mul', 'sub']);
  assert.deepEqual(byOp(generate(ops.slice(1, 4), seededRng(3))), { sub: 17, mul: 17, div: 16 });
});

test('every number stays in its operation’s range and every answer is right', () => {
  const ops = [{ id: 'add', min: 3, max: 19 }, { id: 'sub', min: 4, max: 12 }, { id: 'mul', min: 2, max: 9 }, { id: 'div', min: 5, max: 100 }];
  const range = Object.fromEntries(ops.map((o) => [o.id, o]));
  for (let seed = 0; seed < 200; seed += 1) {
    for (const p of generate(ops, seededRng(seed))) {
      const { min, max } = range[p.op];
      assert.ok(p.a >= min && p.a <= max, `${p.op} ${p.a} outside ${min}–${max}`);
      assert.ok(p.b >= min && p.b <= max, `${p.op} ${p.b} outside ${min}–${max}`);
      const want = { add: p.a + p.b, sub: p.a - p.b, mul: p.a * p.b, div: p.a / p.b }[p.op];
      assert.equal(p.answer, want);
    }
  }
});

test('subtraction answers are always positive', () => {
  for (let seed = 0; seed < 200; seed += 1) {
    for (const p of generate([{ id: 'sub', min: 0, max: 3 }], seededRng(seed))) {
      assert.ok(p.answer > 0, `${p.a} − ${p.b}`);
    }
  }
  // The narrowest range that works still works.
  for (const p of generate([{ id: 'sub', min: 7, max: 8 }], seededRng(4))) assert.deepEqual([p.a, p.b, p.answer], [8, 7, 1]);
});

test('division never leaves a remainder', () => {
  for (let seed = 0; seed < 200; seed += 1) {
    for (const p of generate([{ id: 'div', min: 1, max: 100 }], seededRng(seed))) {
      assert.equal(p.a % p.b, 0, `${p.a} ÷ ${p.b}`);
      assert.ok(Number.isInteger(p.answer));
    }
  }
});

test('divisionPairs skips giveaways when the range has real problems', () => {
  const pairs = divisionPairs(1, 100);
  assert.ok(pairs.length > 0);
  for (const [n, d] of pairs) {
    assert.equal(n % d, 0);
    assert.ok(d !== 1 && n !== d && n !== 0);
  }
  // 1–3 has no real problems, so the easy ones are all there is.
  assert.deepEqual(divisionPairs(1, 3), [[1, 1], [2, 1], [3, 1], [2, 2], [3, 3]]);
  // A dividend of 0 is allowed only as a last resort; never divide by 0.
  assert.deepEqual(divisionPairs(0, 1), [[0, 1], [1, 1]]);
  for (const [, d] of divisionPairs(0, 30)) assert.ok(d > 0);
});

test('problems do not repeat while the range has unused ones', () => {
  const problems = generate([{ id: 'mul', min: 1, max: 12 }], seededRng(5));
  assert.equal(new Set(problems.map((p) => `${p.a}x${p.b}`)).size, problems.length);
  // A tiny range has to repeat, and still fills the worksheet.
  assert.equal(generate([{ id: 'add', min: 1, max: 2 }], seededRng(6)).length, TOTAL);
});

test('validateSettings checks the form', () => {
  assert.equal(validateSettings(defaultSettings()).errors.general, 'Pick at least one kind of problem.');

  const ok = validateSettings(settingsWith({ add: { on: true, min: '1', max: '19' }, div: { on: true, min: '1', max: '100' } }));
  assert.deepEqual(ok.errors, {});
  assert.deepEqual(ok.ops, [{ id: 'add', min: 1, max: 19 }, { id: 'div', min: 1, max: 100 }]);

  const bad = validateSettings(settingsWith({
    add: { on: true, min: '', max: '5' },
    sub: { on: true, min: '4', max: '4' },
    mul: { on: true, min: '9', max: '2' },
    div: { on: true, min: '0', max: '0' },
  }));
  assert.deepEqual(Object.keys(bad.errors).sort(), ['add', 'div', 'mul', 'sub']);
  assert.deepEqual(bad.ops, []);

  assert.match(validateSettings(settingsWith({ add: { on: true, min: '1', max: '10000' } })).errors.add, /9999/);
  // Settings for operations that are off are not checked.
  assert.deepEqual(validateSettings(settingsWith({ add: { on: true }, sub: { on: false, min: 'x', max: '' } })).errors, {});
});

test('parseWhole accepts whole numbers only', () => {
  assert.equal(parseWhole('12'), 12);
  assert.equal(parseWhole(' 0 '), 0);
  assert.equal(parseWhole(7), 7);
  for (const v of ['', '-1', '1.5', 'abc', '1e3', null, undefined]) assert.equal(parseWhole(v), null, String(v));
});
