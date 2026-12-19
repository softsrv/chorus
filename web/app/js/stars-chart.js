// Pure helpers for the stars-per-day chart on the grown-ups' member page:
// the summary, the scale and the points. No DOM here, so
// web/jstest/app-stars-chart.test.mjs runs them as shipped.

const WEEK = 7;

// starsSummary averages a stars-per-day history ({date, stars} oldest first,
// as the server sends it). Days before memberSince (the kid was not in the
// family yet) are left out, so a new kid's averages are not dragged down.
// perWeek is perDay over a 7-day week.
export function starsSummary(days, memberSince = '') {
  const counted = (days || []).filter((d) => !memberSince || d.date >= memberSince);
  const total = counted.reduce((sum, d) => sum + d.stars, 0);
  const perDay = counted.length ? total / counted.length : 0;
  const best = counted.reduce((top, d) => Math.max(top, d.stars), 0);
  return { total, days: counted.length, perDay, perWeek: perDay * WEEK, best };
}

// averageText shows an average with at most one decimal: 3, 2.5, 0.3.
export function averageText(n) {
  const rounded = Math.round(n * 10) / 10;
  return Number.isInteger(rounded) ? String(rounded) : rounded.toFixed(1);
}

// niceMax is the top of the chart's scale: the smallest 1, 2 or 5 times a
// power of ten at or above the best day, and 5 when nothing was earned.
export function niceMax(best) {
  if (!(best > 0)) return 5;
  const pow = 10 ** Math.floor(Math.log10(best));
  for (const m of [1, 2, 5]) if (m * pow >= best) return m * pow;
  return 10 * pow;
}

// chartPoints places each day on a 0–100 square: x from the first day (0) to
// today (100), y from the bottom (0 stars) to the top of the scale (100).
export function chartPoints(days, max) {
  const n = (days || []).length;
  return (days || []).map((d, i) => ({
    date: d.date,
    stars: d.stars,
    x: n > 1 ? (i / (n - 1)) * 100 : 50,
    y: max > 0 ? (Math.min(d.stars, max) / max) * 100 : 0,
  }));
}

// linePath and areaPath are SVG path data for the points in a viewBox of
// 0 0 100 100 (y grows downwards there, so it is flipped).
export function linePath(points) {
  return points.map((p, i) => `${i ? 'L' : 'M'}${round(p.x)} ${round(100 - p.y)}`).join(' ');
}

export function areaPath(points) {
  if (!points.length) return '';
  return `${linePath(points)} L${round(points.at(-1).x)} 100 L${round(points[0].x)} 100 Z`;
}

// round keeps path data short: two decimals are finer than a pixel.
const round = (n) => Number(n.toFixed(2));
