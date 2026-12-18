import { ApiError, api, session } from './api.js';
import { busy, emoji, field, h, input, mount } from './dom.js';
import { avatar, brand, confirmSheet, empty, errorText, loading, pinPad, sectionHead, sheet, toast } from './ui.js';
import { addDays, ageRangeText, agoText, comboQuests, dateRangeText, eventWindowText, formatQuestNotes, forMemberPlan, goTrim, isEvent, localToday, parseAgeLimit, parseQuestNotes, plural, questIcon, questNotesLength, repeatText, rewardIcon, sortVacations, tripDays, vacationStatus } from './util.js';
import { adminHeaders, memberById, store } from './store.js';
import { signOut } from './auth.js';
import { ROUTES, go, grownupsRoute } from './nav.js';
import { toolsTab } from './tools.js';
import { LIMITS } from './contract.gen.js';
import { AGE_STARS_HINT } from './contract.gen.js';
import { AGE_COMBO_BONUS_HINT } from './contract.gen.js';
import { textProblem } from './form-limits.js';
import { pinInput, validPin } from './pin-input.js';
import { wordAgeField } from './word-age.js';

const TABS = [
  ['approvals', '✅', 'Approvals'],
  ['family', '👨‍👩‍👧', 'Family'],
  ['quests', '🗺️', 'Quests'],
  ['rewards', '🎁', 'Rewards'],
  ['tools', '📚', 'Educational tools'],
  ['settings', '⚙️', 'Settings'],
];

const PIN_ERRORS = new Set(['admin_pin_required', 'wrong_pin']);

// askAdminPin shows the PIN pad for the grown-up PIN and keeps it on success.
async function askAdminPin(title = 'Grown-ups only') {
  const pin = await pinPad({
    title,
    subtitle: 'Enter the grown-up PIN',
    hero: h('div', { class: 'auth-emoji' }, emoji('🔐')),
    check: async (p) => {
      try {
        await api('POST', `/households/${store.household.id}/admin-pin/verify`, { pin: p });
        return true;
      } catch (err) {
        if (err instanceof ApiError && err.code === 'wrong_pin') return 'That’s not the grown-up PIN.';
        throw err;
      }
    },
  });
  if (pin !== null) store.adminPin = pin;
  return pin !== null;
}

// admin sends a grown-up request with the admin PIN. When the server says the
// PIN is missing or wrong (it was set or changed on another device), it asks
// once more and retries.
async function admin(method, path, body) {
  try {
    return await api(method, path, body, { headers: adminHeaders() });
  } catch (err) {
    if (!(err instanceof ApiError) || err.status !== 403 || !PIN_ERRORS.has(err.code)) throw err;
    store.adminPin = null;
    store.adminPinSet = true;
    if (!(await askAdminPin('Grown-up PIN needed'))) throw err;
    return api(method, path, body, { headers: adminHeaders() });
  }
}

const hpath = (rest = '') => `/households/${store.household.id}${rest}`;

export async function grownupsView(root, tab = 'approvals') {
  if (!TABS.some(([id]) => id === tab)) tab = 'approvals';
  if (!store.adminPin) {
    mount(root, loading('Checking the grown-up lock…'));
    try {
      const st = await api('GET', hpath('/admin-pin'));
      store.adminPinSet = st.set;
    } catch (err) {
      toast(errorText(err), 'error');
    }
    if (store.adminPinSet && !(await askAdminPin())) { go(ROUTES.home); return; }
  }

  const body = h('div', { class: 'stack-l' }, loading());
  const pendingBadge = h('span', { class: 'badge hidden' });
  const tabs = h('nav', { class: 'gu-tabs', attrs: { role: 'tablist', 'aria-label': 'Grown-up sections' } },
    TABS.map(([id, icon, label]) => h('button', {
      type: 'button',
      onclick: () => go(grownupsRoute(id)),
      attrs: { role: 'tab', 'aria-selected': String(id === tab) },
    }, emoji(icon), label, id === 'approvals' && pendingBadge)));

  mount(root, h('div', { class: 'page' },
    h('header', { class: 'topbar' }, brand(), h('span', { class: 'spacer' }),
      h('button', { class: 'btn btn-grape btn-small', type: 'button', onclick: () => go(ROUTES.home) }, emoji('🔒'), 'Done')),
    h('div', { class: 'gu-head' },
      h('h1', { text: 'Grown-ups corner' }),
      h('p', { class: 'muted', text: store.household.name })),
    tabs,
    body));

  const ctx = {
    body,
    admin,
    hpath,
    setBadge: (n) => { pendingBadge.textContent = String(n); pendingBadge.classList.toggle('hidden', !n); },
    rerender: () => draw(),
  };
  const draw = async () => {
    try {
      const view = await ({ approvals: approvalsTab, family: familyTab, quests: questsTab, rewards: rewardsTab, tools: toolsTab, settings: settingsTab })[tab](ctx);
      mount(body, view);
    } catch (err) {
      mount(body, empty('🙈', 'Couldn’t load this', errorText(err), h('button', { class: 'btn btn-grape', text: 'Try again', onclick: draw })));
    }
  };
  await draw();
  if (tab !== 'approvals') countPending().then(ctx.setBadge).catch(() => {});
}

async function countPending() {
  const [q, r] = await Promise.all([admin('GET', hpath('/quests/pending')), admin('GET', hpath('/reward-redemptions/pending'))]);
  return (q.items || []).length + (r.items || []).length;
}

async function refreshMembers() {
  const res = await api('GET', hpath('/family-members'));
  store.members = res.items || [];
}

const memberAvatar = (id, name) => avatar(memberById(id) || { id, name }, 'm');

// ── Approvals ─────────────────────────────────────────────────────────────
async function approvalsTab(ctx) {
  const [q, r] = await Promise.all([admin('GET', hpath('/quests/pending')), admin('GET', hpath('/reward-redemptions/pending'))]);
  const quests = q.items || [];
  const rewards = r.items || [];
  ctx.setBadge(quests.length + rewards.length);

  const decide = (btn, fn) => busy(btn, async () => {
    try { await fn(); } catch (err) { toast(errorText(err), 'error'); }
    await refreshMembers().catch(() => {});
    ctx.rerender();
  });

  const questItems = quests.map((c) => {
    const names = (c.members || []).map((x) => x.member_name);
    const who = names.length > 1 ? names.join(' & ') : c.member_name;
    const yes = h('button', { class: 'btn btn-mint btn-small', type: 'button', text: 'Approve ✓' });
    const no = h('button', { class: 'btn btn-soft btn-small', type: 'button', text: 'Not done' });
    yes.addEventListener('click', () => decide(yes, async () => {
      const res = await admin('POST', hpath(`/quest-completions/${c.completion_id}/approve`), {});
      const extras = [];
      if (res.streak_bonus > 0) extras.push(`🔥 +${res.streak_bonus} streak bonus (${res.streak_count} in a row)`);
      for (const b of res.combo_bonuses || []) extras.push(`🔗 +${b.bonus_points} for ${b.name}`);
      toast(`Approved! ${who} got their stars.${extras.length ? ` ${extras.join(' · ')}` : ''}`, 'good');
    }));
    no.addEventListener('click', async () => {
      const ok = await confirmSheet({ title: 'Send it back?', message: `${who} won’t get stars for ${c.name}, and the quest goes back in the pool.`, yes: 'Send back', danger: true });
      if (ok) decide(no, () => admin('POST', hpath(`/quest-completions/${c.completion_id}/reject`), {}));
    });
    // Each member's entry is what they will be paid, scaled by their age.
    const pts = (c.members || []).length > 1
      ? c.members.map((x) => `${x.member_name} +${x.points + (x.teamwork_bonus ?? c.teamwork_bonus ?? 0)}`).join(', ')
      : `+${c.members?.[0]?.points ?? c.points} stars`;
    return h('div', { class: 'gu-item' },
      memberAvatar(c.member_id, c.member_name),
      h('div', { class: 'gi-body' },
        h('div', { class: 'gi-title' }, `${c.word ? '📖' : questIcon(c.name)} `, h('span', { text: c.name })),
        c.word && h('div', { class: 'gi-word' }, 'Their word: ', h('strong', { text: c.word }), h('span', { class: 'muted', text: ' · Did they use it in a sentence?' })),
        h('div', { class: 'gi-sub', text: `${who} · ${agoText(c.done_at)} · ${pts}` })),
      h('div', { class: 'gi-actions' }, no, yes));
  });

  const rewardItems = rewards.map((x) => {
    const m = memberById(x.member_id);
    const yes = h('button', { class: 'btn btn-mint btn-small', type: 'button', text: 'Say yes ✓' });
    const no = h('button', { class: 'btn btn-soft btn-small', type: 'button', text: 'Not now' });
    yes.addEventListener('click', () => decide(yes, async () => {
      const res = await admin('POST', hpath(`/reward-redemptions/${x.id}/approve`), {});
      toast(`🎁 ${x.description} for ${x.member_name}! They have ${plural(res.member.points, 'star')} left.`, 'good');
    }));
    no.addEventListener('click', () => decide(no, () => admin('POST', hpath(`/reward-redemptions/${x.id}/reject`), {})));
    return h('div', { class: 'gu-item' },
      memberAvatar(x.member_id, x.member_name),
      h('div', { class: 'gi-body' },
        h('div', { class: 'gi-title' }, `${rewardIcon(x.description)} `, h('span', { text: x.description })),
        h('div', { class: 'gi-sub', text: `${x.member_name} · asked ${agoText(x.requested_at)} · costs ${x.cost} (has ${m ? m.points : '?'})` })),
      h('div', { class: 'gi-actions' }, no, yes));
  });

  return h('div', { class: 'stack-l' },
    !store.adminPinSet && h('div', { class: 'notice' }, emoji('🔓'),
      h('span', { text: 'Tip: set a grown-up PIN so kids can’t approve their own quests.' }),
      h('span', { class: 'spacer' }),
      h('a', { class: 'btn btn-sun btn-small', href: grownupsRoute('settings'), text: 'Set PIN' })),
    h('section', { class: 'stack' }, sectionHead('Finished quests', quests.length || null),
      questItems.length ? h('div', { class: 'gu-list' }, questItems) : empty('🧹', 'Nothing to check', 'Finished quests show up here for you to approve.')),
    h('section', { class: 'stack' }, sectionHead('Treasure requests', rewards.length || null),
      rewardItems.length ? h('div', { class: 'gu-list' }, rewardItems) : empty('🎁', 'No requests', 'When a kid asks for a reward, it lands here.')));
}

// ── Family ────────────────────────────────────────────────────────────────
async function familyTab(ctx) {
  // Vacations are the family section's own: if they cannot load, the rest of
  // the tab still shows, with the error in the vacations section. Birthdays
  // likewise: when they cannot load, rows say so and the sheet leaves them be.
  const [, trips, bdays] = await Promise.all([
    refreshMembers(),
    admin('GET', hpath('/vacations')).then((res) => ({ items: res.items || [] }), (err) => ({ error: err })),
    admin('GET', hpath('/family-members/birthdays')).then((res) => new Map((res.items || []).map((b) => [b.member_id, b])), () => null),
  ]);
  const today = localToday(store.household.timezone);
  const awayNow = new Set((trips.items || [])
    .filter((v) => vacationStatus(v, today).when === 'now')
    .flatMap((v) => v.member_ids || []));
  const items = store.members.map((m) => {
    const btn = (text, cls, fn) => {
      const b = h('button', { class: `btn ${cls} btn-small`, type: 'button', text });
      b.addEventListener('click', () => fn(b));
      return b;
    };
    // undefined when birthdays failed to load: the sheet then hides the field.
    const bday = bdays ? (bdays.get(m.id) || { birthday: null, age: null }) : undefined;
    const ageText = !bday ? '🎂 ?' : bday.age === null ? '🎂 No birthday' : `🎂 Age ${bday.age}`;
    return h('div', { class: 'gu-item' },
      avatar(m, 'm'),
      h('div', { class: 'gi-body' },
        h('div', { class: 'gi-title' }, h('span', { text: m.name }),
          awayNow.has(m.id) && h('span', { class: 'chip chip-sky' }, emoji('🏖️'), 'On vacation')),
        h('div', { class: 'gi-sub', text: `⭐ ${m.points} · ${ageText} · ${m.has_pin ? '🔒 Has a secret code' : 'No secret code'}` })),
      h('div', { class: 'gi-actions' },
        btn('Stars ±', 'btn-sun', () => starsSheet(m, ctx)),
        btn('Edit', 'btn-soft', () => memberSheet(m, ctx, bday)),
        btn('Remove', 'btn-ghost', async (b) => {
          const ok = await confirmSheet({ title: `Remove ${m.name}?`, message: 'Their stars and history go too. Quests they’re holding go back to the pool.', yes: 'Remove', danger: true });
          if (!ok) return;
          await busy(b, async () => {
            try { await admin('DELETE', hpath(`/family-members/${m.id}`)); toast(`${m.name} was removed.`); } catch (err) { toast(errorText(err), 'error'); }
          });
          ctx.rerender();
        })));
  });
  return h('div', { class: 'stack-l' },
    h('section', { class: 'stack' },
      sectionHead('Your family', store.members.length || null, h('button', { class: 'btn btn-grape btn-small', type: 'button', onclick: () => memberSheet(null, ctx) }, emoji('➕'), 'Add a kid')),
      items.length ? h('div', { class: 'gu-list' }, items) : empty('🐣', 'No one here yet', `Add each kid with a name and an optional ${LIMITS.PIN_DIGITS}-digit secret code.`,
        h('button', { class: 'btn btn-grape', type: 'button', text: 'Add your first kid', onclick: () => memberSheet(null, ctx) }))),
    vacationsSection(trips, today, ctx));
}

// ── Vacations (on the Family tab) ─────────────────────────────────────────
// A vacation keeps the chosen kids' streaks safe while they're away. The
// server owns every rule (dates, limits, who), so its refusals show on the
// matching field of the sheet.
function vacationsSection(trips, today, ctx) {
  const plan = store.members.length > 0 && h('button', { class: 'btn btn-sky btn-small', type: 'button', onclick: () => vacationSheet(today, ctx) }, emoji('🧳'), 'Plan a vacation');
  const head = sectionHead('Vacations', trips.items?.length || null, plan);
  if (trips.error) {
    return h('section', { class: 'stack' }, head,
      empty('🙈', 'Couldn’t load vacations', errorText(trips.error), h('button', { class: 'btn btn-grape', type: 'button', text: 'Try again', onclick: () => ctx.rerender() })));
  }
  const list = sortVacations(trips.items, today);
  if (!list.length) {
    return h('section', { class: 'stack' }, head,
      empty('🏖️', 'No trips planned', 'Going away? Plan a vacation and streaks stay safe while the kids are gone.',
        store.members.length > 0 && h('button', { class: 'btn btn-sky', type: 'button', onclick: () => vacationSheet(today, ctx) }, emoji('🧳'), 'Plan a vacation')));
  }
  const rows = list.map((v) => {
    const status = vacationStatus(v, today);
    const who = (v.member_ids || []).map(memberById).filter(Boolean);
    const del = h('button', { class: 'btn btn-ghost btn-small', type: 'button', text: status.when === 'past' ? 'Clear' : 'Cancel trip' });
    del.addEventListener('click', async () => {
      if (status.when !== 'past') {
        const ok = await confirmSheet({
          title: 'Cancel this vacation?',
          message: status.when === 'now'
            ? 'Streaks stop being protected right away, so the kids need to get back to their quests.'
            : 'Streaks won’t be protected on those days.',
          yes: 'Cancel trip', no: 'Keep it', danger: true,
        });
        if (!ok) return;
      }
      await busy(del, async () => {
        try {
          await admin('DELETE', hpath(`/vacations/${v.id}`));
          if (status.when !== 'past') toast('Vacation cancelled.');
        } catch (err) {
          // Already gone (removed on another device): the refresh shows that.
          if (!(err instanceof ApiError) || err.status !== 404) toast(errorText(err), 'error');
        }
      });
      ctx.rerender();
    });
    const chipClass = { now: 'chip-sky', soon: 'chip-mint', past: '' }[status.when];
    return h('div', { class: `gu-item${status.when === 'past' ? ' faded' : ''}` },
      h('div', { class: 'gi-icon' }, emoji(status.when === 'past' ? '📸' : status.when === 'now' ? '🏖️' : '🧳')),
      h('div', { class: 'gi-body' },
        h('div', { class: 'gi-title' },
          h('span', { text: dateRangeText(v.start_date, v.end_date, today) }),
          h('span', { class: `chip ${chipClass}`.trim(), text: status.text })),
        h('div', { class: 'gi-sub' },
          who.length > 0 && h('span', { class: 'mini-avatars' }, who.map((m) => avatar(m, 'xs'))),
          h('span', { text: `${who.length ? who.map((m) => m.name).join(', ') : 'No one left on this trip'} · ${plural(tripDays(v.start_date, v.end_date), 'day')}` }))),
      h('div', { class: 'gi-actions' }, del));
  });
  return h('section', { class: 'stack' }, head, h('div', { class: 'gu-list' }, rows));
}

function vacationSheet(today, ctx) {
  // Who's going: one big toggle per kid, all picked to start (families mostly
  // travel together), plus a shortcut to flip everyone.
  const picked = new Set(store.members.map((m) => m.id));
  const toggles = store.members.map((m) => {
    const b = h('button', { class: 'pick', type: 'button', attrs: { 'aria-pressed': 'true' } }, avatar(m, 's'), h('span', { text: m.name }), h('span', { class: 'pick-tick', text: '✓', attrs: { 'aria-hidden': 'true' } }));
    b.addEventListener('click', () => { if (picked.has(m.id)) picked.delete(m.id); else picked.add(m.id); sync(); });
    return { m, b };
  });
  const all = h('button', { class: 'btn btn-ghost btn-small', type: 'button' });
  all.addEventListener('click', () => {
    if (picked.size === store.members.length) picked.clear(); else store.members.forEach((m) => picked.add(m.id));
    sync();
  });
  const whoErr = h('div', { class: 'field-error', attrs: { 'aria-live': 'polite' } });
  const who = h('div', { class: 'field', attrs: { role: 'group', 'aria-label': 'Who’s going?' } },
    h('div', { class: 'row' }, h('span', { class: 'field-label', text: 'Who’s going?' }), h('span', { class: 'spacer' }), store.members.length > 1 && all),
    h('div', { class: 'pick-list' }, toggles.map((t) => t.b)),
    whoErr);

  const startIn = input({ type: 'date', value: today, min: today, max: addDays(today, LIMITS.MAX_VACATION_LEAD_DAYS), required: true });
  const endIn = input({ type: 'date', value: addDays(today, Math.min(7, LIMITS.MAX_VACATION_DAYS) - 1), min: today, required: true });
  const start = field('First day away', startIn);
  const end = field('Last day away', endIn);
  const summary = h('p', { class: 'form-note', attrs: { 'aria-live': 'polite' } });

  const save = h('button', { class: 'btn btn-sky', type: 'submit' }, emoji('🧳'), 'Save vacation');
  const form = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => { e.preventDefault(); busy(save, send); } },
    h('p', { class: 'muted', text: 'While they’re away, missed days won’t break anyone’s streak. When they’re back they get their usual time to pick their quests up again.' }),
    who,
    h('div', { class: 'grid-2' }, start, end),
    summary,
    save);
  const s = sheet({ title: '🏖️ Plan a vacation', body: form });

  function sync() {
    for (const { m, b } of toggles) b.setAttribute('aria-pressed', String(picked.has(m.id)));
    all.textContent = picked.size === store.members.length ? 'Clear all' : 'Pick everyone';
    if (picked.size) whoErr.textContent = '';
    // The trip length includes both the start and end days.
    if (startIn.value) {
      endIn.min = startIn.value;
      endIn.max = addDays(startIn.value, LIMITS.MAX_VACATION_DAYS - 1);
      if (endIn.value && endIn.value < startIn.value) endIn.value = startIn.value;
    }
    const days = tripDays(startIn.value, endIn.value);
    const names = store.members.filter((m) => picked.has(m.id)).map((m) => m.name);
    const whoText = names.length === store.members.length && names.length > 1 ? 'Everyone' : names.join(', ');
    summary.textContent = days && names.length
      ? `${whoText} · ${plural(days, 'day')} away (${dateRangeText(startIn.value, endIn.value, today)})`
      : 'Pick who’s going and when.';
  }
  startIn.addEventListener('change', sync);
  endIn.addEventListener('change', sync);
  sync();

  async function send() {
    start.setError(''); end.setError(''); whoErr.textContent = '';
    let bad = false;
    if (!picked.size) { whoErr.textContent = 'Pick at least one kid.'; bad = true; }
    if (!startIn.value) { start.setError('Pick the first day.'); bad = true; } else if (startIn.value < today) { start.setError('Pick today or a later day.'); bad = true; } else if (startIn.value > addDays(today, LIMITS.MAX_VACATION_LEAD_DAYS)) { start.setError(`Pick a day within the next ${plural(LIMITS.MAX_VACATION_LEAD_DAYS, 'day')}.`); bad = true; }
    if (!endIn.value) { end.setError('Pick the last day.'); bad = true; } else if (startIn.value && endIn.value < startIn.value) { end.setError('The last day can’t be before the first.'); bad = true; } else if (tripDays(startIn.value, endIn.value) > LIMITS.MAX_VACATION_DAYS) { end.setError(`A vacation can be up to ${plural(LIMITS.MAX_VACATION_DAYS, 'day')}.`); bad = true; }
    if (bad) return;
    try {
      await admin('POST', hpath('/vacations'), { start_date: startIn.value, end_date: endIn.value, member_ids: [...picked] });
      toast('Vacation saved. Have a great trip! 🏖️', 'good');
      s.close();
      ctx.rerender();
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        const f = err.fields || {};
        if (f.start_date) start.setError(f.start_date);
        if (f.end_date) end.setError(f.end_date);
        if (f.member_ids) whoErr.textContent = f.member_ids;
        if (!f.start_date && !f.end_date && !f.member_ids) toast(errorText(err), 'error');
      } else if (err instanceof ApiError && err.status === 404) {
        // A kid was removed on another device: refresh the family and say so.
        toast('Someone on that list isn’t in the family any more. Please check and try again.', 'error');
        s.close();
        ctx.rerender();
      } else toast(errorText(err), 'error');
    }
  }
}

// memberSheet adds or edits a kid. bday is the member's {birthday, age, word_age} from the
// birthdays list; undefined (it failed to load) hides both fields, so a save cannot clear them.
function memberSheet(m, ctx, bday) {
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
      const res = await admin('POST', hpath(`/family-members/${m.id}/points-adjustments`), { points: sign * n, reason: why });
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

// ── Quests ────────────────────────────────────────────────────────────────
async function questsTab(ctx) {
  // Combos are their own section: if they cannot load, the quests still show,
  // with the error in the combos section.
  const [quests, library, combos] = await Promise.all([
    allQuests(),
    api('GET', '/quest-library'),
    api('GET', hpath('/combos')).then((res) => ({ items: res.items || [] }), (err) => ({ error: err })),
  ]);
  const have = new Set(quests.map((q) => q.library_id).filter(Boolean));
  const items = quests.map((q) => {
    // A Word of the Day quest is set up in Educational tools, not edited here.
    const edit = q.word_of_the_day
      ? h('a', { class: 'btn btn-soft btn-small', href: grownupsRoute('tools'), text: 'Set up' })
      : h('button', { class: 'btn btn-soft btn-small', type: 'button', text: 'Edit', onclick: () => questSheet(q, ctx) });
    const del = h('button', { class: 'btn btn-ghost btn-small', type: 'button', text: 'Delete' });
    del.addEventListener('click', async () => {
      const ok = await confirmSheet({ title: `Delete ${q.name}?`, message: 'It disappears for everyone. Stars already earned stay.', yes: 'Delete', danger: true });
      if (!ok) return;
      await busy(del, async () => {
        try { await admin('DELETE', hpath(`/quests/${q.id}`)); } catch (err) { toast(errorText(err), 'error'); }
      });
      ctx.rerender();
    });
    const holder = q.claimed_by && memberById(q.claimed_by);
    const status = questStatus(q, holder);
    let kind = isEvent(q) ? `🎉 ${eventWindowText(q, localToday(store.household?.timezone))}` : repeatText(q.repeat_days);
    const gifts = isEvent(q) ? parseQuestNotes(q.notes).rewards.length : 0;
    if (gifts > 0) kind += ` · 🎁 ${plural(gifts, 'reward')}`;
    if (q.min_age != null || q.max_age != null) {
      kind += ` · 🎂 ${ageRangeText(q.min_age, q.max_age)}`;
      const left = (q.ineligible_member_ids || []).map(memberById).filter(Boolean).map((x) => x.name);
      if (left.length) kind += ` (not ${left.join(', ')})`;
    }
    if (q.word_of_the_day) kind = `📖 Daily word${q.streak_bonus > 0 ? ` · 🔥 +${q.streak_bonus} streak` : ''}`;
    const forWho = q.for_member_id && memberById(q.for_member_id);
    if (forWho) kind += ` · 👤 Just for ${forWho.name}`;
    return h('div', { class: 'gu-item' },
      h('div', { class: 'gi-icon' }, emoji(q.word_of_the_day ? '📖' : questIcon(q.name))),
      h('div', { class: 'gi-body' },
        h('div', { class: 'gi-title', text: q.name }),
        h('div', { class: 'gi-sub', text: `⭐ ${q.points} · ${kind} · ${status}${q.shareable ? ' · 🤝 Team quest' : ''}` })),
      h('div', { class: 'gi-actions' }, del, edit));
  });
  const libItems = (library.items || []).filter((l) => !have.has(l.id)).map((l) => {
    const b = h('button', { class: 'lib-item', type: 'button', attrs: { 'aria-label': `Add ${l.name}` } },
      emoji(questIcon(l.name)),
      h('div', {}, h('div', { class: 'li-name', text: l.name }), h('div', { class: 'li-sub', text: `⭐ ${l.points} · ${repeatText(l.repeat_days)}` })),
      h('span', { class: 'plus', text: '+' }));
    b.addEventListener('click', () => busy(b, async () => {
      try { await admin('POST', hpath('/quests/from-library'), { library_id: l.id }); toast(`Added ${l.name}!`, 'good'); ctx.rerender(); } catch (err) { toast(errorText(err), 'error'); }
    }));
    return b;
  });
  return h('div', { class: 'gu-grid cols' },
    h('section', { class: 'stack' },
      sectionHead('Household quests', quests.length || null, h('button', { class: 'btn btn-grape btn-small', type: 'button', onclick: () => questSheet(null, ctx) }, emoji('➕'), 'New quest')),
      items.length ? h('div', { class: 'gu-list' }, items) : empty('🗺️', 'No quests yet', 'Make your own, or tap an idea to add it.')),
    h('div', { class: 'stack-l' },
      combosSection(combos, quests, ctx),
      libItems.length > 0 && h('section', { class: 'stack' },
        sectionHead('Quick ideas', null),
        h('div', { class: 'library' }, libItems))));
}

// allQuests reads every page of the household's quests, so the list and the
// combos name every quest, however many there are.
async function allQuests() {
  const page = await api('GET', hpath(`/quests?limit=${LIMITS.MAX_PAGE_SIZE}`));
  const all = [...(page.items || [])];
  let next = page.next_offset;
  for (let pages = 1; next !== null && next !== undefined; pages += 1) {
    if (pages >= 100) throw new Error('There are too many quests to show.');
    const more = await api('GET', hpath(`/quests?limit=${LIMITS.MAX_PAGE_SIZE}&offset=${next}`));
    all.push(...(more.items || []));
    next = more.next_offset;
  }
  return all;
}

// ── Combos (on the Quests tab) ────────────────────────────────────────────
// A combo links two or more quests: a kid who marks them all done on the same
// day gets bonus stars when the last one is approved. The server owns the
// rules; its refusals show on the matching field of the sheet.
function combosSection(combos, quests, ctx) {
  const canMake = quests.length >= 2;
  const add = canMake && h('button', { class: 'btn btn-sky btn-small', type: 'button', onclick: () => comboSheet(null, quests, ctx) }, emoji('🔗'), 'New combo');
  const head = sectionHead('Combos', combos.items?.length || null, add);
  if (combos.error) {
    return h('section', { class: 'stack' }, head,
      empty('🙈', 'Couldn’t load combos', errorText(combos.error), h('button', { class: 'btn btn-grape', type: 'button', text: 'Try again', onclick: () => ctx.rerender() })));
  }
  if (!combos.items.length) {
    return h('section', { class: 'stack' }, head,
      empty('🔗', 'No combos yet', canMake
        ? 'Link two or more quests. Do them all on the same day for bonus stars!'
        : 'Add at least two quests, then link them into a combo for bonus stars.',
      add && h('button', { class: 'btn btn-sky', type: 'button', onclick: () => comboSheet(null, quests, ctx) }, emoji('🔗'), 'Make a combo')));
  }
  const rows = combos.items.map((c) => {
    const linked = comboQuests(c, quests);
    const edit = h('button', { class: 'btn btn-soft btn-small', type: 'button', text: 'Edit', onclick: () => comboSheet(c, quests, ctx) });
    const del = h('button', { class: 'btn btn-ghost btn-small', type: 'button', text: 'Delete' });
    del.addEventListener('click', async () => {
      const ok = await confirmSheet({ title: `Delete ${c.name}?`, message: 'The quests stay. Bonus stars already earned stay too.', yes: 'Delete', danger: true });
      if (!ok) return;
      await busy(del, async () => {
        try {
          await admin('DELETE', hpath(`/combos/${c.id}`));
        } catch (err) {
          // Already gone (removed on another device): the refresh shows that.
          if (!(err instanceof ApiError) || err.status !== 404) toast(errorText(err), 'error');
        }
      });
      ctx.rerender();
    });
    const names = linked.quests.map((q) => q.name).join(' + ') || 'No quests left';
    return h('div', { class: `gu-item${linked.pays ? '' : ' faded'}` },
      h('div', { class: 'gi-icon' }, emoji('🔗')),
      h('div', { class: 'gi-body' },
        h('div', { class: 'gi-title' }, h('span', { text: c.name }),
          !linked.pays && h('span', { class: 'chip', text: 'Needs 2+ quests' })),
        h('div', { class: 'gi-sub', text: `⭐ +${c.bonus_points} · ${names}` })),
      h('div', { class: 'gi-actions' }, del, edit));
  });
  return h('section', { class: 'stack' }, head, h('div', { class: 'gu-list' }, rows));
}

function comboSheet(c, quests, ctx) {
  const name = field('Combo name', input({ value: c?.name || '', placeholder: 'e.g. Morning routine' }));
  const bonus = field('Bonus stars', input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_COMBO_BONUS_POINTS, value: String(c?.bonus_points ?? 10) }), AGE_COMBO_BONUS_HINT);
  // Which quests: one toggle per household quest, the combo's own picked.
  const picked = new Set(comboQuests(c, quests).quests.map((q) => q.id));
  const toggles = quests.map((q) => {
    const b = h('button', { class: 'pick', type: 'button' }, emoji(questIcon(q.name)), h('span', { text: q.name }), h('span', { class: 'pick-tick', text: '✓', attrs: { 'aria-hidden': 'true' } }));
    b.addEventListener('click', () => { if (picked.has(q.id)) picked.delete(q.id); else picked.add(q.id); sync(); });
    return { q, b };
  });
  const whichErr = h('div', { class: 'field-error', attrs: { 'aria-live': 'polite' } });
  const which = h('div', { class: 'field', attrs: { role: 'group', 'aria-label': 'Which quests?' } },
    h('span', { class: 'field-label', text: 'Which quests? (pick 2 or more)' }),
    h('div', { class: 'pick-list' }, toggles.map((t) => t.b)),
    whichErr);
  which.setError = (msg) => { whichErr.textContent = msg || ''; };
  const sync = () => {
    for (const { q, b } of toggles) b.setAttribute('aria-pressed', String(picked.has(q.id)));
    if (picked.size >= 2) whichErr.textContent = '';
  };
  sync();
  const fields = { name, bonus_points: bonus, quest_ids: which };
  const save = h('button', { class: 'btn btn-sky', type: 'submit' }, emoji('🔗'), c ? 'Save combo' : 'Add combo');
  const form = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => { e.preventDefault(); busy(save, send); } },
    name, bonus, which, save);
  const s = sheet({ title: c ? 'Edit combo' : '🔗 New combo', body: form });
  name.querySelector('input').focus();

  async function send() {
    Object.values(fields).forEach((f) => f.setError(''));
    if (picked.size < 2) { which.setError('Pick at least two quests.'); return; }
    const n = goTrim(name.querySelector('input').value);
    const problem = textProblem(n, LIMITS.MIN_COMBO_NAME_RUNES, LIMITS.MAX_COMBO_NAME_RUNES, 'Please add a combo name.');
    if (problem) { name.setError(problem); return; }
    const body = {
      name: n,
      bonus_points: Number(bonus.querySelector('input').value),
      // Household order, not tap order, so the list reads the same everywhere.
      quest_ids: quests.filter((q) => picked.has(q.id)).map((q) => q.id),
    };
    try {
      if (c) await admin('PUT', hpath(`/combos/${c.id}`), body);
      else await admin('POST', hpath('/combos'), body);
      toast(c ? 'Combo saved!' : `🔗 ${body.name} added!`, 'good');
      s.close();
      ctx.rerender();
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        let shown = false;
        for (const [k, msg] of Object.entries(err.fields)) if (fields[k]) { fields[k].setError(msg); shown = true; }
        if (!shown) toast(errorText(err), 'error');
      } else toast(errorText(err), 'error');
    }
  }
}

// questStatus is the admin row's status word. A completion being checked comes
// ahead of an event's Done; the server's event_done is the only done rule.
function questStatus(q, holder) {
  if (isEvent(q)) {
    if (q.awaiting_approval) return 'Being checked';
    if (q.event_done) return 'Done';
    if (q.available) return 'Ready to pick';
    if (holder) return `${holder.name} is on it`;
    return q.event_state === 'before' ? 'Not open yet' : 'Ended';
  }
  if (q.available) return 'Ready to pick';
  return holder ? `${holder.name} is on it` : 'Resting';
}

function questSheet(q, ctx) {
  const name = field('Quest name', input({ value: q?.name || '', placeholder: 'e.g. Feed the cat' }));
  const points = field('Stars', input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_QUEST_POINTS, value: String(q?.points ?? 5) }), AGE_STARS_HINT);
  const repeatInput = input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_QUEST_REPEAT_DAYS, max: LIMITS.MAX_QUEST_REPEAT_DAYS, step: 1, value: String(q?.repeat_days ?? 1) });
  const repeat = field('Number of days', repeatInput);
  // An event's notes text is a description plus a Rewards list; the form shows
  // them apart. A normal quest's notes stay one text, whatever they hold.
  const seed = isEvent(q) ? parseQuestNotes(q.notes) : { description: q?.notes || '', rewards: [] };
  const notesArea = h('textarea', { class: 'input', value: seed.description, placeholder: 'Tips for doing it well' });
  const notes = field('Notes (optional)', notesArea);
  const notesLabel = notes.querySelector('label');
  const rewardInputs = [];
  const rewardList = h('div', { class: 'stack' });
  const addReward = (value = '') => {
    const inp = input({ value, placeholder: 'e.g. Ice cream trip', attrs: { 'aria-label': 'Reward' } });
    const row = h('div', { class: 'reward-row' }, inp);
    const del = h('button', { class: 'btn btn-ghost btn-small', type: 'button', text: '✕', attrs: { 'aria-label': 'Remove reward' } });
    del.addEventListener('click', () => { rewardInputs.splice(rewardInputs.indexOf(inp), 1); row.remove(); });
    row.append(del);
    rewardInputs.push(inp);
    rewardList.append(row);
  };
  const clearRewards = () => { rewardInputs.length = 0; rewardList.replaceChildren(); };
  const addBtn = h('button', { class: 'btn btn-soft btn-small', type: 'button' }, emoji('➕'), 'Add a reward');
  addBtn.addEventListener('click', () => addReward());
  const rewards = h('div', { class: 'field' }, h('label', { text: 'Rewards (optional)' }), rewardList, addBtn);
  const rewardValues = () => rewardInputs.map((i) => i.value);
  const streak = field('Streak bonus (optional)', input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_QUEST_STREAK_BONUS, value: String(q?.streak_bonus ?? 0) }), 'Extra stars from the 3rd time in a row.');
  const shareBox = h('input', { type: 'checkbox', checked: Boolean(q?.shareable) });
  const shareable = h('label', { class: 'check' }, shareBox, 'Team quest (kids can do it together)');
  const teamwork = field('Teamwork bonus', input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_TEAMWORK_BONUS, value: String(q?.teamwork_bonus ?? 0) }), 'Extra stars each teammate gets.');
  // Just for: each picked kid gets their own copy that only they see and
  // can pick. A team quest is for everyone, so the two exclude each other.
  const picked = new Set(q?.for_member_id ? [q.for_member_id] : []);
  const picks = store.members.map((m) => {
    const b = h('button', { class: 'pick', type: 'button', attrs: { 'aria-pressed': String(picked.has(m.id)) } }, avatar(m, 's'), h('span', { text: m.name }), h('span', { class: 'pick-tick', text: '✓', attrs: { 'aria-hidden': 'true' } }));
    b.addEventListener('click', () => { if (picked.has(m.id)) picked.delete(m.id); else picked.add(m.id); b.setAttribute('aria-pressed', String(picked.has(m.id))); syncTeam(); });
    return b;
  });
  const forErr = h('div', { class: 'field-error', attrs: { 'aria-live': 'polite' } });
  const forNote = h('div', { class: 'tiny muted' });
  const forWho = h('div', { class: `field${picks.length ? '' : ' hidden'}`, attrs: { role: 'group', 'aria-label': 'Just for' } },
    h('span', { class: 'field-label', text: 'Just for (optional)' }), h('div', { class: 'pick-list' }, picks), forNote, forErr);
  forWho.setError = (msg) => { forErr.textContent = msg || ''; };
  const syncTeam = () => {
    teamwork.classList.toggle('hidden', !shareBox.checked);
    shareBox.disabled = picked.size > 0;
    picks.forEach((b) => { b.disabled = shareBox.checked; });
    forNote.textContent = shareBox.checked ? 'A team quest is for everyone.'
      : picked.size > 1 ? 'Each kid gets their own copy that only they can see.'
        : picked.size ? 'Only this kid can see and pick it.' : 'Leave blank so anyone can pick it.';
  };
  shareBox.addEventListener('change', syncTeam);
  syncTeam();
  // Special event: one-time, on a date or a range (household-local days).
  const eventBox = h('input', { type: 'checkbox', checked: isEvent(q) });
  const eventToggle = h('label', { class: 'check' }, eventBox, 'Special event (one-time, on a date or dates)');
  const today = localToday(store.household?.timezone);
  const startIn = input({ type: 'date', value: q?.event_start_date || today });
  const endIn = input({ type: 'date', value: q?.event_end_date || '' });
  const eventStart = field('First day', startIn);
  const eventEnd = field('Last day (optional)', endIn, 'Leave blank for a single day.');
  const eventDates = h('div', { class: 'grid-2' }, eventStart, eventEnd);
  let wasEvent = eventBox.checked;
  // The text as the form first showed it, and the split of it the event view
  // shows. Turning Special event off with neither touched puts the text back
  // exactly: the split is lossy (a bare 'Rewards:' heading, spacing), and a
  // preview must not rewrite notes the grown-up never edited.
  let split = isEvent(q) ? { raw: q.notes || '', description: seed.description, rewards: seed.rewards } : null;
  const untouched = () => split !== null && notesArea.value === split.description
    && JSON.stringify(rewardValues().filter((r) => r !== '')) === JSON.stringify(split.rewards);
  const syncEvent = () => {
    const on = eventBox.checked;
    if (on && !wasEvent) {
      // Split the typed text into a description and reward rows.
      const raw = notesArea.value;
      const parts = parseQuestNotes(raw);
      split = { raw, description: parts.description, rewards: parts.rewards };
      notesArea.value = parts.description;
      parts.rewards.forEach((r) => addReward(r));
    } else if (!on && wasEvent) {
      // Fold the rows back into the text: nothing typed is lost, and nothing
      // untouched is rewritten.
      notesArea.value = untouched() ? split.raw : formatQuestNotes(notesArea.value, rewardValues());
      split = null;
      clearRewards();
    }
    if (on && rewardInputs.length === 0) addReward();
    wasEvent = on;
    notesLabel.textContent = on ? 'Description (optional)' : 'Notes (optional)';
    rewards.classList.toggle('hidden', !on);
    eventDates.classList.toggle('hidden', !on);
    repeat.classList.toggle('hidden', on);
    streak.classList.toggle('hidden', on);
  };
  seed.rewards.forEach((r) => addReward(r));
  eventBox.addEventListener('change', syncEvent);
  syncEvent();
  // Age range: both ends inclusive, a blank end is no limit.
  const ageIn = (v) => input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_QUEST_AGE, max: 999, step: 1, value: v == null ? '' : String(v), placeholder: 'Any' });
  const minIn = ageIn(q?.min_age);
  const maxIn = ageIn(q?.max_age);
  const minAge = field('Youngest age', minIn);
  const maxAge = field('Oldest age', maxIn);
  const ages = h('div', { class: 'stack' },
    h('div', { class: 'grid-2' }, minAge, maxAge),
    h('div', { class: 'tiny muted', text: 'Only kids in this age range can pick it. Leave both blank for all ages. Kids with no birthday set can always pick it.' }));
  const fields = { name, points, repeat_days: repeat, notes, streak_bonus: streak, teamwork_bonus: teamwork, min_age: minAge, max_age: maxAge, event_start_date: eventStart, event_end_date: eventEnd, for_member_id: forWho };
  const save = h('button', { class: 'btn btn-grape', type: 'submit', text: q ? 'Save quest' : 'Add quest' });
  const form = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => { e.preventDefault(); busy(save, send); } },
    name, eventToggle, eventDates, h('div', { class: 'grid-2' }, points, repeat), notes, rewards, h('div', { class: 'grid-2' }, streak, h('div', { class: 'stack' }, shareable, teamwork)), forWho, ages, save);
  const s = sheet({ title: q ? 'Edit quest' : 'New quest', body: form });
  name.querySelector('input').focus();

  async function send() {
    Object.values(fields).forEach((f) => f.setError(''));
    const num = (f) => Number(f.querySelector('input').value);
    const isEv = eventBox.checked;
    const start = startIn.value;
    if (isEv && !start) { eventStart.setError('Pick the first day.'); return; }
    const plainNotes = goTrim(notesArea.value);
    if (isEv && questNotesLength(notesArea.value, rewardValues()) > LIMITS.MAX_QUEST_NOTES_RUNES) {
      notes.setError(`Description and rewards are too long: ${LIMITS.MAX_QUEST_NOTES_RUNES} characters at most.`);
      return;
    }
    const notesProblem = !isEv && textProblem(plainNotes, LIMITS.MIN_QUEST_NOTES_RUNES, LIMITS.MAX_QUEST_NOTES_RUNES, 'Please add notes.');
    if (notesProblem) { notes.setError(notesProblem); return; }
    const ageOf = (inp) => {
      const age = inp.validity?.badInput ? undefined : parseAgeLimit(inp.value);
      return age !== null && age < LIMITS.MIN_QUEST_AGE ? undefined : age;
    };
    const lo = ageOf(minIn);
    const hi = ageOf(maxIn);
    if (lo === undefined) minAge.setError('Use a whole number, like 8.');
    if (hi === undefined) maxAge.setError('Use a whole number, like 12.');
    if (lo === undefined || hi === undefined) return;
    if (lo !== null && hi !== null && lo > hi) { maxAge.setError('The oldest age can’t be below the youngest.'); return; }
    const n = goTrim(name.querySelector('input').value);
    const nameProblem = textProblem(n, LIMITS.MIN_QUEST_NAME_RUNES, LIMITS.MAX_QUEST_NAME_RUNES, 'Please add a quest name.');
    if (nameProblem) { name.setError(nameProblem); return; }
    const days = isEv ? 1 : Number(repeatInput.value);
    if (!isEv && (repeatInput.validity?.badInput || !/^\d+$/.test(repeatInput.value) || days < LIMITS.MIN_QUEST_REPEAT_DAYS)) {
      repeat.setError(`Use a whole number of days, at least ${LIMITS.MIN_QUEST_REPEAT_DAYS}.`);
      return;
    }
    if (!isEv && days > LIMITS.MAX_QUEST_REPEAT_DAYS) {
      repeat.setError(`Use at most ${LIMITS.MAX_QUEST_REPEAT_DAYS} days.`);
      return;
    }
    const body = {
      name: n,
      points: num(points),
      // An event never repeats and has no streak, whatever the hidden fields hold.
      repeat_days: days,
      notes: isEv ? formatQuestNotes(notesArea.value, rewardValues()) : plainNotes,
      streak_bonus: isEv ? 0 : num(streak),
      shareable: shareBox.checked,
      teamwork_bonus: shareBox.checked ? num(teamwork) : 0,
      min_age: lo,
      max_age: hi,
      event_start_date: isEv ? start : null,
      // A blank last day means a single day: the API wants both dates.
      event_end_date: isEv ? (endIn.value || start) : null,
    };
    const plan = forMemberPlan(q?.for_member_id, [...picked]);
    body.for_member_id = plan.keep;
    try {
      if (q) await admin('PUT', hpath(`/quests/${q.id}`), body);
      else await admin('POST', hpath('/quests'), body);
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        let shown = false;
        for (const [k, msg] of Object.entries(err.fields)) if (fields[k]) { fields[k].setError(msg); shown = true; }
        if (!shown) toast(errorText(err), 'error');
      } else toast(errorText(err), 'error');
      return;
    }
    // One copy for each other picked kid. The first write is already saved,
    // so a copy that fails is named and the list is refreshed anyway.
    const failed = [];
    for (const id of plan.copies) {
      try { await admin('POST', hpath('/quests'), { ...body, for_member_id: id }); } catch { failed.push(memberById(id)?.name || 'a kid'); }
    }
    if (failed.length) toast(`Saved, but couldn’t add a copy for ${failed.join(', ')}. Try again.`, 'error');
    else toast(q ? 'Quest saved!' : `${questIcon(body.name)} ${body.name} added!`, 'good');
    s.close();
    ctx.rerender();
  }
}

// ── Rewards ───────────────────────────────────────────────────────────────
async function rewardsTab(ctx) {
  const [list, library] = await Promise.all([api('GET', hpath('/rewards')), api('GET', '/reward-library')]);
  const rewards = (list.items || []).slice().sort((a, b) => a.cost - b.cost);
  const have = new Set(rewards.map((r) => r.library_id).filter(Boolean));
  const items = rewards.map((r) => {
    const edit = h('button', { class: 'btn btn-soft btn-small', type: 'button', text: 'Edit', onclick: () => rewardSheet(r, ctx) });
    const del = h('button', { class: 'btn btn-ghost btn-small', type: 'button', text: 'Delete' });
    del.addEventListener('click', async () => {
      const ok = await confirmSheet({ title: `Delete ${r.description}?`, message: 'Requests already made keep their price.', yes: 'Delete', danger: true });
      if (!ok) return;
      await busy(del, async () => {
        try { await admin('DELETE', hpath(`/rewards/${r.id}`)); } catch (err) { toast(errorText(err), 'error'); }
      });
      ctx.rerender();
    });
    return h('div', { class: 'gu-item' },
      h('div', { class: 'gi-icon' }, emoji(rewardIcon(r.description))),
      h('div', { class: 'gi-body' }, h('div', { class: 'gi-title', text: r.description }), h('div', { class: 'gi-sub', text: `⭐ ${r.cost}` })),
      h('div', { class: 'gi-actions' }, del, edit));
  });
  const libItems = (library.items || []).filter((l) => !have.has(l.id)).map((l) => {
    const b = h('button', { class: 'lib-item', type: 'button', attrs: { 'aria-label': `Add ${l.description}` } },
      emoji(rewardIcon(l.description)),
      h('div', {}, h('div', { class: 'li-name', text: l.description }), h('div', { class: 'li-sub', text: `⭐ ${l.cost}` })),
      h('span', { class: 'plus', text: '+' }));
    b.addEventListener('click', () => busy(b, async () => {
      try { await admin('POST', hpath('/rewards/from-library'), { library_id: l.id }); toast(`Added ${l.description}!`, 'good'); ctx.rerender(); } catch (err) { toast(errorText(err), 'error'); }
    }));
    return b;
  });
  return h('div', { class: 'gu-grid cols' },
    h('section', { class: 'stack' },
      sectionHead('Treasure chest', rewards.length || null, h('button', { class: 'btn btn-grape btn-small', type: 'button', onclick: () => rewardSheet(null, ctx) }, emoji('➕'), 'New reward')),
      items.length ? h('div', { class: 'gu-list' }, items) : empty('🎁', 'No rewards yet', 'Give the kids something to save up for.')),
    libItems.length > 0 && h('section', { class: 'stack' }, sectionHead('Quick ideas', null), h('div', { class: 'library' }, libItems)));
}

function rewardSheet(r, ctx) {
  const description = field('Reward', input({ value: r?.description || '', placeholder: 'e.g. Pizza night' }));
  const cost = field('Costs (stars)', input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_REWARD_COST, value: String(r?.cost ?? 50) }));
  const save = h('button', { class: 'btn btn-grape', type: 'submit', text: r ? 'Save reward' : 'Add reward' });
  const form = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => { e.preventDefault(); busy(save, send); } }, description, cost, save);
  const s = sheet({ title: r ? 'Edit reward' : 'New reward', body: form });
  description.querySelector('input').focus();
  async function send() {
    description.setError(''); cost.setError('');
    const text = goTrim(description.querySelector('input').value);
    const problem = textProblem(text, LIMITS.MIN_REWARD_DESCRIPTION_RUNES, LIMITS.MAX_REWARD_DESCRIPTION_RUNES, 'Please add a reward.');
    if (problem) { description.setError(problem); return; }
    const body = { description: text, cost: Number(cost.querySelector('input').value) };
    try {
      if (r) await admin('PUT', hpath(`/rewards/${r.id}`), body);
      else await admin('POST', hpath('/rewards'), body);
      toast(r ? 'Reward saved!' : `${rewardIcon(body.description)} ${body.description} added!`, 'good');
      s.close();
      ctx.rerender();
    } catch (err) {
      if (err instanceof ApiError && err.status === 422 && (err.fields.description || err.fields.cost)) {
        description.setError(err.fields.description || '');
        cost.setError(err.fields.cost || '');
      } else toast(errorText(err), 'error');
    }
  }
}

// ── Settings ──────────────────────────────────────────────────────────────
async function settingsTab(ctx) {
  const hh = store.household;
  const name = field('Household name', input({ value: hh.name }));
  const zones = typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('timeZone') : [];
  const tzSel = h('select', { class: 'input' }, [...new Set([hh.timezone, 'UTC', ...zones])].map((z) => h('option', { value: z, text: z.replace(/_/g, ' ') })));
  tzSel.value = hh.timezone;
  const tz = field('Time zone', tzSel, 'Quests reset at midnight here.');
  const saveHh = h('button', { class: 'btn btn-grape', type: 'submit', text: 'Save' });
  const hhForm = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => {
    e.preventDefault();
    busy(saveHh, async () => {
      const n = goTrim(name.querySelector('input').value);
      const problem = textProblem(n, LIMITS.MIN_HOUSEHOLD_NAME_RUNES, LIMITS.MAX_HOUSEHOLD_NAME_RUNES, 'Please add a household name.');
      name.setError(problem);
      if (problem) return;
      try {
        store.household = { ...hh, ...(await admin('PUT', hpath(), { name: n, timezone: tzSel.value })) };
        toast('Saved!', 'good');
        ctx.rerender();
      } catch (err) {
        if (err instanceof ApiError && err.fields.name) name.setError(err.fields.name);
        else toast(errorText(err), 'error');
      }
    });
  } }, name, tz, saveHh);

  const newPin = field(store.adminPinSet ? 'New grown-up PIN' : 'Grown-up PIN', pinInput(), 'Needed to open this corner and approve quests.');
  const setPin = h('button', { class: 'btn btn-grape', type: 'submit', text: store.adminPinSet ? 'Change PIN' : 'Set PIN' });
  const removePin = store.adminPinSet && h('button', { class: 'btn btn-ghost', type: 'button', text: 'Remove PIN' });
  const pinForm = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => {
    e.preventDefault();
    busy(setPin, async () => {
      newPin.setError('');
      const p = newPin.querySelector('input').value.trim();
      if (!validPin(p)) { newPin.setError(`Use exactly ${LIMITS.PIN_DIGITS} digits.`); return; }
      try {
        await admin('PUT', hpath('/admin-pin'), { pin: p });
        store.adminPin = p;
        store.adminPinSet = true;
        toast('Grown-up PIN saved. 🔐', 'good');
        ctx.rerender();
      } catch (err) { toast(errorText(err), 'error'); }
    });
  } }, newPin, h('div', { class: 'row wrap' }, setPin, removePin));
  if (removePin) removePin.addEventListener('click', async () => {
    const ok = await confirmSheet({ title: 'Remove the grown-up PIN?', message: 'Anyone using this device could open the grown-ups corner.', yes: 'Remove', danger: true });
    if (!ok) return;
    await busy(removePin, async () => {
      try {
        await admin('DELETE', hpath('/admin-pin'));
        store.adminPin = null;
        store.adminPinSet = false;
        toast('PIN removed.');
        ctx.rerender();
      } catch (err) { toast(errorText(err), 'error'); }
    });
  });

  const out = h('button', { class: 'btn btn-coral', type: 'button', text: 'Sign out' });
  out.addEventListener('click', () => busy(out, async () => { await signOut(); go(ROUTES.landing); }));

  return h('div', { class: 'gu-grid cols' },
    h('section', { class: 'card stack' }, h('h2', { class: 'card-title' }, emoji('🏡'), 'Household'), hhForm),
    h('section', { class: 'card stack' }, h('h2', { class: 'card-title' }, emoji('🔐'), 'Grown-up PIN'), pinForm),
    h('section', { class: 'card stack' }, h('h2', { class: 'card-title' }, emoji('👤'), 'Your account'),
      h('p', { class: 'muted' }, 'Signed in as ', h('strong', { text: session.user?.email || '' })),
      h('div', { class: 'row wrap' }, out)));
}
