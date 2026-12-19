// One kid's page in the grown-ups' Family tab (#/grownups/family/<id>): their
// stars per day over the last month with averages, and every grown-up change
// to them: stars ±, Edit and Remove (which asks for their first name, typed).
// grownups.js mounts it and passes ctx: { admin, hpath, rerender,
// refreshMembers }. memberSheet is also the Family tab's "Add a kid" sheet.
import { ApiError } from './api.js';
import { busy, emoji, field, h, input, svg } from './dom.js';
import { avatar, confirmNameSheet, empty, errorText, look, sheet, toast } from './ui.js';
import { dateRangeText, goTrim, localToday, plural } from './util.js';
import { memberById, store } from './store.js';
import { go, grownupsRoute } from './nav.js';
import { LIMITS } from './contract.gen.js';
import { textProblem } from './form-limits.js';
import { pinInput, validPin } from './pin-input.js';
import { wordAgeField } from './word-age.js';
import { areaPath, averageText, chartPoints, linePath, niceMax, starsSummary } from './stars-chart.js';

const backToFamily = () => go(grownupsRoute('family'));

export async function memberPage(ctx, id) {
  await ctx.refreshMembers();
  const m = memberById(id);
  if (!m) {
    return empty('🔍', 'Not in the family', 'This kid isn’t in your family anymore.',
      h('button', { class: 'btn btn-grape', type: 'button', text: 'Back to the family', onclick: backToFamily }));
  }
  // The chart and the birthday are the page's own parts: when either cannot
  // load, the rest of the page still shows.
  const [bdays, stars] = await Promise.all([
    ctx.admin('GET', ctx.hpath('/family-members/birthdays')).then((res) => new Map((res.items || []).map((b) => [b.member_id, b])), () => null),
    ctx.admin('GET', ctx.hpath(`/family-members/${m.id}/stars-per-day`)).then((res) => ({ res }), (err) => ({ err })),
  ]);
  // undefined when birthdays failed to load: the Edit sheet then hides the field.
  const bday = bdays ? (bdays.get(m.id) || { birthday: null, age: null, word_age: null }) : undefined;
  const ageText = !bday ? '🎂 ?' : bday.age === null ? '🎂 No birthday' : `🎂 Age ${bday.age}`;
  const btn = (text, cls, fn) => {
    const b = h('button', { class: `btn ${cls}`, type: 'button' }, text);
    b.addEventListener('click', () => fn(b));
    return b;
  };
  const remove = btn('Remove from family', 'btn-coral btn-small', async (b) => {
    const ok = await confirmNameSheet({ title: `Remove ${m.name}?`, name: m.name, message: `${m.name}’s stars and history go too, and quests they’re holding go back to the pool. This can’t be undone.` });
    if (!ok) return;
    await busy(b, async () => {
      try {
        await ctx.admin('DELETE', ctx.hpath(`/family-members/${m.id}`));
        toast(`${m.name} was removed.`);
        backToFamily();
      } catch (err) { toast(errorText(err), 'error'); }
    });
  });

  return h('div', { class: 'stack-l' },
    h('div', null, h('button', { class: 'btn btn-ghost btn-small', type: 'button', onclick: backToFamily }, '← Family')),
    h('section', { class: 'card gu-kid' },
      avatar(m, 'm'),
      h('div', { class: 'gk-body' },
        h('h2', { text: m.name }),
        h('div', { class: 'gk-sub' },
          h('span', { class: 'chip chip-star', text: `⭐ ${plural(m.points, 'star')}` }),
          h('span', { class: 'chip', text: ageText }),
          h('span', { class: 'chip', text: m.has_pin ? '🔒 Has a secret code' : 'No secret code' }))),
      h('div', { class: 'gk-actions' },
        btn('Stars ±', 'btn-sun', () => starsSheet(m, ctx)),
        btn('Edit', 'btn-soft', () => memberSheet(m, ctx, bday)))),
    starsCard(m, stars),
    h('section', { class: 'card card-tight gk-danger' },
      h('div', { class: 'gk-danger-text' },
        h('h3', { text: 'Remove from family' }),
        h('p', { class: 'muted small', text: `Takes away ${m.name} and all their stars and history. You’ll type their first name to be sure.` })),
      remove));
}

// ── Stars per day ─────────────────────────────────────────────────────────
function starsCard(m, { res, err }) {
  const days = res?.days || [];
  const head = h('div', { class: 'card-title' }, emoji('📈'), h('h3', { text: 'Stars per day' }), h('span', { class: 'spacer' }), days.length > 0 && h('span', { class: 'muted small', text: `Last ${days.length} days` }));
  if (err) return h('section', { class: 'card stack' }, head, h('p', { class: 'muted', text: `Couldn’t load ${m.name}’s stars. ${errorText(err)}` }));
  const since = res.member_since || '';
  const sum = starsSummary(days, since);
  const tile = (label, value, note) => h('div', { class: 'stat' }, h('div', { class: 'stat-num', text: value }), h('div', { class: 'stat-label', text: label }), note && h('div', { class: 'tiny muted', text: note }));
  const joined = since && days.length && since > days[0].date;
  return h('section', { class: 'card stack' }, head,
    h('div', { class: 'stats' },
      tile('Average per day', averageText(sum.perDay)),
      tile('Average per week', averageText(sum.perWeek)),
      tile('Total', String(sum.total), `best day: ${sum.best}`)),
    starsChart(m, days, sum),
    joined && h('p', { class: 'tiny muted', text: `Averages count from ${dateRangeText(since, since, localToday(store.household?.timezone))}, when ${m.name} joined.` }));
}

// starsChart is a line of the kid's stars per day: an SVG stretched to the
// plot (strokes keep their width), with HTML labels and dots on top so text
// stays readable at any width.
function starsChart(m, days, sum) {
  const max = niceMax(sum.best);
  const pts = chartPoints(days, max);
  const today = localToday(store.household?.timezone);
  const plot = h('div', { class: 'chart-plot' },
    svg('svg', { class: 'chart-svg', viewBox: '0 0 100 100', preserveAspectRatio: 'none', 'aria-hidden': 'true', focusable: 'false' },
      [50, 100].map((y) => svg('line', { class: 'chart-grid', x1: 0, x2: 100, y1: y, y2: y, 'vector-effect': 'non-scaling-stroke' })),
      svg('path', { class: 'chart-area', d: areaPath(pts) }),
      svg('path', { class: 'chart-line', d: linePath(pts), 'vector-effect': 'non-scaling-stroke' })),
    pts.map((p) => {
      const label = `${dateRangeText(p.date, p.date, today)}: ${plural(p.stars, 'star')}`;
      const dot = h('span', { class: `chart-dot${p.stars ? '' : ' zero'}`, title: label, attrs: { 'aria-hidden': 'true' } });
      dot.style.left = `${p.x}%`;
      dot.style.bottom = `${p.y}%`;
      return dot;
    }));
  const yLabel = (value, at) => {
    const l = h('span', { text: String(value) });
    l.style.bottom = `${at}%`;
    return l;
  };
  const first = days[0]?.date;
  const middle = days[Math.floor(days.length / 2)]?.date;
  const dayText = (d) => (d === today ? 'Today' : d ? dateRangeText(d, d, today) : '');
  return h('figure', { class: `chart theme-${look(m).color}`, attrs: { role: 'img', 'aria-label': `${m.name} earned ${plural(sum.total, 'star')} in the last ${days.length} days; the best day had ${sum.best}.` } },
    h('div', { class: 'chart-y', attrs: { 'aria-hidden': 'true' } }, yLabel(0, 0), yLabel(max / 2, 50), yLabel(max, 100)),
    plot,
    h('div', { class: 'chart-x', attrs: { 'aria-hidden': 'true' } }, h('span', { text: dayText(first) }), h('span', { text: dayText(middle) }), h('span', { text: dayText(days.at(-1)?.date) })));
}

// memberSheet adds or edits a kid. bday is the member's {birthday, age, word_age} from the
// birthdays list; undefined (it failed to load) hides both fields, so a save cannot clear them.
export function memberSheet(m, ctx, bday) {
  const { admin, hpath } = ctx;
  const name = field('Name', input({ value: m?.name || '', autocomplete: 'off', placeholder: 'e.g. Sam' }));
  const today = localToday(store.household?.timezone);
  const bdayIn = input({ type: 'date', value: bday?.birthday || '', max: today });
  const birthday = (!m || bday) && field('Birthday (optional)', bdayIn, 'Lets you make quests for certain ages, and older kids earn more stars. Only grown-ups see it.');
  const accepted = { name: m?.name, birthday: bday?.birthday ?? null, word_age: bday?.word_age ?? null }, wordAge = wordAgeField(m, bday, accepted); // what the server holds; each write advances its field
  const pin = field(m ? 'New secret code (optional)' : 'Secret code (optional)', pinInput(), m?.has_pin ? 'Leave empty to keep the current code.' : `${LIMITS.PIN_DIGITS} digits. Kids type it to open their page.`);
  const removePin = m?.has_pin ? h('label', { class: 'check' }, h('input', { type: 'checkbox' }), 'Remove the secret code') : null;
  const save = h('button', { class: 'btn btn-grape', type: 'submit', text: m ? 'Save' : 'Add to family' });
  const form = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => { e.preventDefault(); busy(save, send); } }, name, birthday, wordAge?.el, pin, removePin, save);
  const s = sheet({ title: m ? `Edit ${m.name}` : 'Add a kid', body: form });
  name.querySelector('input').focus();

  async function send() {
    name.setError(''); pin.setError(''); if (birthday) birthday.setError('');
    const n = goTrim(name.querySelector('input').value);
    const p = pin.querySelector('input').value.trim();
    const bd = birthday ? bdayIn.value : '';
    const problem = (!m || n !== accepted.name) && textProblem(n, LIMITS.MIN_MEMBER_NAME_RUNES, LIMITS.MAX_MEMBER_NAME_RUNES, 'Please add a name.');
    if (problem) { name.setError(problem); return; }
    if (birthday && bdayIn.validity?.badInput) { birthday.setError('Pick a full date.'); return; }
    if (bd > today) { birthday.setError('A birthday can’t be in the future.'); return; }
    if (p && !validPin(p)) { pin.setError(`Use exactly ${LIMITS.PIN_DIGITS} digits.`); return; }
    if (wordAge && !wordAge.check()) return;
    const putWordAge = (word_age) => admin('PUT', hpath(`/family-members/${m.id}/word-age`), { word_age });
    try {
      if (!m) {
        const made = await admin('POST', hpath('/family-members'), p ? { name: n, pin: p } : { name: n });
        try {
          if (bd) await admin('PUT', hpath(`/family-members/${made.id}/birthday`), { birthday: bd });
          toast(`Welcome to the family, ${n}! 🎉`, 'good');
        } catch (err) {
          // The kid is in; only the birthday is missing. Say so and move on.
          toast(`${n} was added, but the birthday didn’t save. Tap Edit to try again. ${errorText(err)}`, 'error');
        }
      } else {
        if (n !== accepted.name) { await admin('PUT', hpath(`/family-members/${m.id}`), { name: n }); accepted.name = n; }
        await wordAge?.save('set', putWordAge);
        if (birthday && (bd || null) !== accepted.birthday) { await admin('PUT', hpath(`/family-members/${m.id}/birthday`), { birthday: bd || null }); accepted.birthday = bd || null; }
        await wordAge?.save('clear', putWordAge);
        if (removePin?.querySelector('input').checked) await admin('DELETE', hpath(`/family-members/${m.id}/pin`));
        else if (p) await admin('PUT', hpath(`/family-members/${m.id}/pin`), { pin: p });
        toast('Saved!', 'good');
      }
      s.close();
      ctx.rerender();
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        if (err.fields.name) name.setError(err.fields.name);
        if (err.fields.birthday && birthday) birthday.setError(err.fields.birthday);
        if (err.fields.pin) pin.setError(err.fields.pin);
        const onWordAge = wordAge ? wordAge.fail(err.fields) : false;
        if (!err.fields.name && !err.fields.pin && !(err.fields.birthday && birthday) && !onWordAge) toast(errorText(err), 'error');
      } else toast(errorText(err), 'error');
    }
  }
}

function starsSheet(m, ctx) {
  const amount = field('How many stars?', input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_ADJUST_POINTS_MAGNITUDE, max: LIMITS.MAX_ADJUST_POINTS_MAGNITUDE, value: '5' }));
  const reason = field('Why? (optional)', input({ placeholder: 'e.g. Helped a neighbor' }));
  const give = h('button', { class: 'btn btn-mint', type: 'button', text: 'Give stars' });
  const take = h('button', { class: 'btn btn-coral', type: 'button', text: 'Take stars' });
  const send = (sign, btn) => busy(btn, async () => {
    amount.setError(''); reason.setError('');
    const n = Number(amount.querySelector('input').value);
    if (!Number.isInteger(n) || n < LIMITS.MIN_ADJUST_POINTS_MAGNITUDE) { amount.setError(`Use a whole number of at least ${LIMITS.MIN_ADJUST_POINTS_MAGNITUDE}.`); return; }
    if (n > LIMITS.MAX_ADJUST_POINTS_MAGNITUDE) { amount.setError(`Use at most ${LIMITS.MAX_ADJUST_POINTS_MAGNITUDE} stars.`); return; }
    const why = goTrim(reason.querySelector('input').value);
    const problem = textProblem(why, LIMITS.MIN_ADJUST_REASON_RUNES, LIMITS.MAX_ADJUST_REASON_RUNES, 'Please add a reason.');
    reason.setError(problem);
    if (problem) return;
    try {
      const res = await ctx.admin('POST', ctx.hpath(`/family-members/${m.id}/points-adjustments`), { points: sign * n, reason: why });
      toast(`${m.name} now has ${plural(res.points, 'star')}.`, 'good');
      s.close();
      ctx.rerender();
    } catch (err) {
      if (err instanceof ApiError && err.fields.points) amount.setError(err.fields.points);
      else toast(errorText(err), 'error');
    }
  });
  give.addEventListener('click', () => send(1, give));
  take.addEventListener('click', () => send(-1, take));
  const s = sheet({ title: `${m.name}’s stars`, body: h('div', { class: 'stack' }, h('p', { class: 'muted', text: `${m.name} has ${plural(m.points, 'star')}.` }), amount, reason), actions: [take, give] });
}
