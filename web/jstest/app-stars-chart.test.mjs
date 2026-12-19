// The pure helpers behind the grown-ups' stars-per-day chart
// (web/app/js/stars-chart.js) and the confirm word that guards removing a kid
// (web/app/js/util.js).
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { areaPath, averageText, chartPoints, linePath, niceMax, starsSummary } from '../app/js/stars-chart.js';
import { confirmWord, confirmWordMatches } from '../app/js/util.js';

const days = (...stars) => stars.map((s, i) => ({ date: `2026-12-${String(i + 1).padStart(2, '0')}`, stars: s }));

test('starsSummary averages every day of the window', () => {
  const sum = starsSummary(days(4, 0, 2, 0, 0, 1, 7, 2));
  assert.deepEqual(sum, { total: 16, days: 8, perDay: 2, perWeek: 14, best: 7 });
});

test('starsSummary leaves out the days before the kid joined', () => {
  const sum = starsSummary(days(0, 0, 0, 6, 0, 3), '2026-12-04');
  assert.equal(sum.days, 3);
  assert.equal(sum.total, 9);
  assert.equal(sum.perDay, 3);
  assert.equal(sum.perWeek, 21);
});

test('starsSummary of nothing is all zeros', () => {
  assert.deepEqual(starsSummary([]), { total: 0, days: 0, perDay: 0, perWeek: 0, best: 0 });
  assert.deepEqual(starsSummary(undefined), { total: 0, days: 0, perDay: 0, perWeek: 0, best: 0 });
});

test('averageText shows at most one decimal', () => {
  assert.equal(averageText(3), '3');
  assert.equal(averageText(2.5), '2.5');
  assert.equal(averageText(10 / 3), '3.3');
  assert.equal(averageText(2.96), '3');
  assert.equal(averageText(0), '0');
});

test('niceMax rounds the best day up to 1, 2 or 5 times a power of ten', () => {
  assert.equal(niceMax(0), 5);
  assert.equal(niceMax(1), 1);
  assert.equal(niceMax(3), 5);
  assert.equal(niceMax(7), 10);
  assert.equal(niceMax(12), 20);
  assert.equal(niceMax(20), 20);
  assert.equal(niceMax(41), 50);
  assert.equal(niceMax(51), 100);
});

test('chartPoints spreads the days across and scales the stars up', () => {
  const pts = chartPoints(days(0, 5, 10), 10);
  assert.deepEqual(pts.map((p) => [p.x, p.y]), [[0, 0], [50, 50], [100, 100]]);
  assert.equal(linePath(pts), 'M0 100 L50 50 L100 0');
  assert.equal(areaPath(pts), 'M0 100 L50 50 L100 0 L100 100 L0 100 Z');
  assert.equal(areaPath([]), '');
  assert.deepEqual(chartPoints(days(3), 5).map((p) => p.x), [50]);
});

test('confirmWord is the first word of the name, split where the server trims', () => {
  assert.equal(confirmWord('Sam'), 'Sam');
  assert.equal(confirmWord('  Mary Jane Watson '), 'Mary');
  assert.equal(confirmWord('Ana\u00a0Lu'), 'Ana');
  assert.equal(confirmWord('🦄 Bo'), '🦄');
});

test('confirmWord falls back to "remove" when the name has nothing typeable', () => {
  assert.equal(confirmWord('\uFEFF'), 'remove');
  assert.equal(confirmWord(''), 'remove');
  assert.equal(confirmWordMatches('Remove', '\uFEFF'), true);
});

test('confirmWordMatches ignores case and surrounding spaces, nothing else', () => {
  assert.equal(confirmWordMatches('sam', 'Sam'), true);
  assert.equal(confirmWordMatches('  MARY ', 'Mary Jane'), true);
  assert.equal(confirmWordMatches('Mary Jane', 'Mary Jane'), false);
  assert.equal(confirmWordMatches('Sa', 'Sam'), false);
  assert.equal(confirmWordMatches('', 'Sam'), false);
  assert.equal(confirmWordMatches('Zoë', 'Zoe\u0308'), true);
});
