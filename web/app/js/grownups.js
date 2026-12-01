import { ApiError, api, session } from './api.js';
import { busy, emoji, field, h, input, mount } from './dom.js';
import { avatar, brand, confirmSheet, empty, errorText, loading, pinPad, sectionHead, sheet, toast } from './ui.js';
import { agoText, plural, questIcon, repeatText, rewardIcon } from './util.js';
import { adminHeaders, memberById, store } from './store.js';
import { signOut } from './auth.js';
import { go } from './nav.js';

const TABS = [
  ['approvals', '✅', 'Approvals'],
  ['family', '👨‍👩‍👧', 'Family'],
  ['quests', '🗺️', 'Quests'],
  ['rewards', '🎁', 'Rewards'],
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
    if (store.adminPinSet && !(await askAdminPin())) { go('#/home'); return; }
  }

  const body = h('div', { class: 'stack-l' }, loading());
  const pendingBadge = h('span', { class: 'badge hidden' });
  const tabs = h('nav', { class: 'gu-tabs', attrs: { role: 'tablist', 'aria-label': 'Grown-up sections' } },
    TABS.map(([id, icon, label]) => h('button', {
      type: 'button',
      onclick: () => go(`#/grownups/${id}`),
      attrs: { role: 'tab', 'aria-selected': String(id === tab) },
    }, emoji(icon), label, id === 'approvals' && pendingBadge)));

  mount(root, h('div', { class: 'page' },
    h('header', { class: 'topbar' }, brand(), h('span', { class: 'spacer' }),
      h('button', { class: 'btn btn-grape btn-small', type: 'button', onclick: () => go('#/home') }, emoji('🔒'), 'Done')),
    h('div', { class: 'gu-head' },
      h('h1', { text: 'Grown-ups corner' }),
      h('p', { class: 'muted', text: store.household.name })),
    tabs,
    body));

  const ctx = {
    body,
    setBadge: (n) => { pendingBadge.textContent = String(n); pendingBadge.classList.toggle('hidden', !n); },
    rerender: () => draw(),
  };
  const draw = async () => {
    try {
      const view = await ({ approvals: approvalsTab, family: familyTab, quests: questsTab, rewards: rewardsTab, settings: settingsTab })[tab](ctx);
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
    const pts = (c.members || []).length > 1
      ? c.members.map((x) => `${x.member_name} +${x.points + (c.teamwork_bonus || 0)}`).join(', ')
      : `+${c.points} stars`;
    return h('div', { class: 'gu-item' },
      memberAvatar(c.member_id, c.member_name),
      h('div', { class: 'gi-body' },
        h('div', { class: 'gi-title' }, `${questIcon(c.name)} `, h('span', { text: c.name })),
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
      h('a', { class: 'btn btn-sun btn-small', href: '#/grownups/settings', text: 'Set PIN' })),
    h('section', { class: 'stack' }, sectionHead('Finished quests', quests.length || null),
      questItems.length ? h('div', { class: 'gu-list' }, questItems) : empty('🧹', 'Nothing to check', 'Finished quests show up here for you to approve.')),
    h('section', { class: 'stack' }, sectionHead('Treasure requests', rewards.length || null),
      rewardItems.length ? h('div', { class: 'gu-list' }, rewardItems) : empty('🎁', 'No requests', 'When a kid asks for a reward, it lands here.')));
}

// ── Family ────────────────────────────────────────────────────────────────
async function familyTab(ctx) {
  await refreshMembers();
  const items = store.members.map((m) => {
    const btn = (text, cls, fn) => {
      const b = h('button', { class: `btn ${cls} btn-small`, type: 'button', text });
      b.addEventListener('click', () => fn(b));
      return b;
    };
    return h('div', { class: 'gu-item' },
      avatar(m, 'm'),
      h('div', { class: 'gi-body' },
        h('div', { class: 'gi-title', text: m.name }),
        h('div', { class: 'gi-sub', text: `⭐ ${m.points} · ${m.has_pin ? '🔒 Has a secret code' : 'No secret code'}` })),
      h('div', { class: 'gi-actions' },
        btn('Stars ±', 'btn-sun', () => starsSheet(m, ctx)),
        btn('Edit', 'btn-soft', () => memberSheet(m, ctx)),
        btn('Remove', 'btn-ghost', async (b) => {
          const ok = await confirmSheet({ title: `Remove ${m.name}?`, message: 'Their stars and history go too. Quests they’re holding go back to the pool.', yes: 'Remove', danger: true });
          if (!ok) return;
          await busy(b, async () => {
            try { await admin('DELETE', hpath(`/family-members/${m.id}`)); toast(`${m.name} was removed.`); } catch (err) { toast(errorText(err), 'error'); }
          });
          ctx.rerender();
        })));
  });
  return h('section', { class: 'stack' },
    sectionHead('Your family', store.members.length || null, h('button', { class: 'btn btn-grape btn-small', type: 'button', onclick: () => memberSheet(null, ctx) }, emoji('➕'), 'Add a kid')),
    items.length ? h('div', { class: 'gu-list' }, items) : empty('🐣', 'No one here yet', 'Add each kid with a name and an optional 4-digit secret code.',
      h('button', { class: 'btn btn-grape', type: 'button', text: 'Add your first kid', onclick: () => memberSheet(null, ctx) })));
}

// A PIN is masked text, not a password field, so password managers don't
// offer to save it or overlay the page.
const pinInput = () => input({ class: 'input pin-input', type: 'text', inputMode: 'numeric', autocomplete: 'off', maxLength: 4, pattern: '[0-9]{4}', placeholder: '••••', attrs: { 'data-1p-ignore': true, 'data-bwignore': true, 'data-lpignore': 'true' } });

function memberSheet(m, ctx) {
  const name = field('Name', input({ value: m?.name || '', maxLength: 100, autocomplete: 'off', placeholder: 'e.g. Sam' }));
  const pin = field(m ? 'New secret code (optional)' : 'Secret code (optional)', pinInput(), m?.has_pin ? 'Leave empty to keep the current code.' : '4 digits. Kids type it to open their page.');
  const removePin = m?.has_pin && h('label', { class: 'check' }, h('input', { type: 'checkbox' }), 'Remove the secret code');
  const save = h('button', { class: 'btn btn-grape', type: 'submit', text: m ? 'Save' : 'Add to family' });
  const form = h('form', { class: 'stack', novalidate: true, onsubmit: (e) => { e.preventDefault(); busy(save, send); } }, name, pin, removePin, save);
  const s = sheet({ title: m ? `Edit ${m.name}` : 'Add a kid', body: form });
  name.querySelector('input').focus();

  async function send() {
    name.setError(''); pin.setError('');
    const n = name.querySelector('input').value.trim();
    const p = pin.querySelector('input').value.trim();
    if (!n) { name.setError('Please add a name.'); return; }
    if (p && !/^\d{4}$/.test(p)) { pin.setError('Use exactly 4 digits.'); return; }
    try {
      if (!m) {
        await admin('POST', hpath('/family-members'), p ? { name: n, pin: p } : { name: n });
        toast(`Welcome to the family, ${n}! 🎉`, 'good');
      } else {
        if (n !== m.name) await admin('PUT', hpath(`/family-members/${m.id}`), { name: n });
        if (removePin?.querySelector('input').checked) await admin('DELETE', hpath(`/family-members/${m.id}/pin`));
        else if (p) await admin('PUT', hpath(`/family-members/${m.id}/pin`), { pin: p });
        toast('Saved!', 'good');
      }
      s.close();
      ctx.rerender();
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        if (err.fields.name) name.setError(err.fields.name);
        if (err.fields.pin) pin.setError(err.fields.pin);
        if (!err.fields.name && !err.fields.pin) toast(errorText(err), 'error');
      } else toast(errorText(err), 'error');
    }
  }
}

function starsSheet(m, ctx) {
  const amount = field('How many stars?', input({ type: 'number', inputMode: 'numeric', min: 1, max: 1000000, value: '5' }));
  const reason = field('Why? (optional)', input({ maxLength: 200, placeholder: 'e.g. Helped a neighbor' }));
  const give = h('button', { class: 'btn btn-mint', type: 'button', text: 'Give stars' });
  const take = h('button', { class: 'btn btn-coral', type: 'button', text: 'Take stars' });
  const send = (sign, btn) => busy(btn, async () => {
    amount.setError('');
    const n = Number(amount.querySelector('input').value);
    if (!Number.isInteger(n) || n <= 0) { amount.setError('Use a whole number above 0.'); return; }
    try {
      const res = await admin('POST', hpath(`/family-members/${m.id}/points-adjustments`), { points: sign * n, reason: reason.querySelector('input').value.trim() });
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
  const [page, library] = await Promise.all([api('GET', hpath('/quests?limit=100')), api('GET', '/quest-library')]);
  const quests = page.items || [];
  const have = new Set(quests.map((q) => q.library_id).filter(Boolean));
  const items = quests.map((q) => {
    const edit = h('button', { class: 'btn btn-soft btn-small', type: 'button', text: 'Edit', onclick: () => questSheet(q, ctx) });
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
    const status = q.available ? 'Ready to pick' : holder ? `${holder.name} is on it` : 'Resting';
    return h('div', { class: 'gu-item' },
      h('div', { class: 'gi-icon' }, emoji(questIcon(q.name))),
      h('div', { class: 'gi-body' },
        h('div', { class: 'gi-title', text: q.name }),
        h('div', { class: 'gi-sub', text: `⭐ ${q.points} · ${repeatText(q.repeat_days)} · ${status}${q.shareable ? ' · 🤝 Team quest' : ''}` })),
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
    libItems.length > 0 && h('section', { class: 'stack' },
      sectionHead('Quick ideas', null),
      h('div', { class: 'library' }, libItems)));
}

const REPEATS = [[1, 'Every day'], [2, 'Every 2 days'], [3, 'Every 3 days'], [7, 'Every week'], [14, 'Every 2 weeks'], [30, 'Every month']];

function questSheet(q, ctx) {
  const name = field('Quest name', input({ value: q?.name || '', maxLength: 200, placeholder: 'e.g. Feed the cat' }));
  const points = field('Stars', input({ type: 'number', inputMode: 'numeric', min: 0, value: String(q?.points ?? 5) }));
  const repeatSel = h('select', { class: 'input' }, REPEATS.map(([d, label]) => h('option', { value: String(d), text: label })));
  if (q && !REPEATS.some(([d]) => d === q.repeat_days)) repeatSel.append(h('option', { value: String(q.repeat_days), text: repeatText(q.repeat_days) }));
  repeatSel.value = String(q?.repeat_days ?? 1);
  const repeat = field('Comes back', repeatSel);
  const notes = field('Notes (optional)', h('textarea', { class: 'input', maxLength: 2000, value: q?.notes || '', placeholder: 'Tips for doing it well' }));
  const streak = field('Streak bonus (optional)', input({ type: 'number', inputMode: 'numeric', min: 0, value: String(q?.streak_bonus ?? 0) }), 'Extra stars from the 3rd time in a row.');
  const shareBox = h('input', { type: 'checkbox', checked: Boolean(q?.shareable) });
  const shareable = h('label', { class: 'check' }, shareBox, 'Team quest (kids can do it together)');
  const teamwork = field('Teamwork bonus', input({ type: 'number', inputMode: 'numeric', min: 0, value: String(q?.teamwork_bonus ?? 0) }), 'Extra stars each teammate gets.');
  const syncTeam = () => teamwork.classList.toggle('hidden', !shareBox.checked);
  shareBox.addEventListener('change', syncTeam);
  syncTeam();
  const fields = { name, points, repeat_days: repeat, notes, streak_bonus: streak, teamwork_bonus: teamwork };
  const save = h('button', { class: 'btn btn-grape', type: 'submit', text: q ? 'Save quest' : 'Add quest' });
  const form = h('form', { class: 'stack', novalidate: true, onsubmit: (e) => { e.preventDefault(); busy(save, send); } },
    name, h('div', { class: 'grid-2' }, points, repeat), notes, h('div', { class: 'grid-2' }, streak, h('div', { class: 'stack' }, shareable, teamwork)), save);
  const s = sheet({ title: q ? 'Edit quest' : 'New quest', body: form });
  name.querySelector('input').focus();

  async function send() {
    Object.values(fields).forEach((f) => f.setError(''));
    const num = (f) => Number(f.querySelector('input, select').value);
    const body = {
      name: name.querySelector('input').value.trim(),
      points: num(points),
      repeat_days: num(repeat),
      notes: notes.querySelector('textarea').value.trim(),
      streak_bonus: num(streak),
      shareable: shareBox.checked,
      teamwork_bonus: shareBox.checked ? num(teamwork) : 0,
      // PUT replaces the whole quest: keep the age range this form doesn't show.
      min_age: q?.min_age ?? null,
      max_age: q?.max_age ?? null,
    };
    try {
      if (q) await admin('PUT', hpath(`/quests/${q.id}`), body);
      else await admin('POST', hpath('/quests'), body);
      toast(q ? 'Quest saved!' : `${questIcon(body.name)} ${body.name} added!`, 'good');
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
  const description = field('Reward', input({ value: r?.description || '', maxLength: 200, placeholder: 'e.g. Pizza night' }));
  const cost = field('Costs (stars)', input({ type: 'number', inputMode: 'numeric', min: 0, value: String(r?.cost ?? 50) }));
  const save = h('button', { class: 'btn btn-grape', type: 'submit', text: r ? 'Save reward' : 'Add reward' });
  const form = h('form', { class: 'stack', novalidate: true, onsubmit: (e) => { e.preventDefault(); busy(save, send); } }, description, cost, save);
  const s = sheet({ title: r ? 'Edit reward' : 'New reward', body: form });
  description.querySelector('input').focus();
  async function send() {
    description.setError(''); cost.setError('');
    const body = { description: description.querySelector('input').value.trim(), cost: Number(cost.querySelector('input').value) };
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
  const name = field('Household name', input({ value: hh.name, maxLength: 200 }));
  const zones = typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('timeZone') : [];
  const tzSel = h('select', { class: 'input' }, [...new Set([hh.timezone, 'UTC', ...zones])].map((z) => h('option', { value: z, text: z.replace(/_/g, ' ') })));
  tzSel.value = hh.timezone;
  const tz = field('Time zone', tzSel, 'Quests reset at midnight here.');
  const saveHh = h('button', { class: 'btn btn-grape', type: 'submit', text: 'Save' });
  const hhForm = h('form', { class: 'stack', novalidate: true, onsubmit: (e) => {
    e.preventDefault();
    busy(saveHh, async () => {
      name.setError('');
      try {
        store.household = { ...hh, ...(await admin('PUT', hpath(), { name: name.querySelector('input').value.trim(), timezone: tzSel.value })) };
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
  const pinForm = h('form', { class: 'stack', novalidate: true, onsubmit: (e) => {
    e.preventDefault();
    busy(setPin, async () => {
      newPin.setError('');
      const p = newPin.querySelector('input').value.trim();
      if (!/^\d{4}$/.test(p)) { newPin.setError('Use exactly 4 digits.'); return; }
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
  out.addEventListener('click', () => busy(out, async () => { await signOut(); go('#/'); }));

  return h('div', { class: 'gu-grid cols' },
    h('section', { class: 'card stack' }, h('h2', { class: 'card-title' }, emoji('🏡'), 'Household'), hhForm),
    h('section', { class: 'card stack' }, h('h2', { class: 'card-title' }, emoji('🔐'), 'Grown-up PIN'), pinForm),
    h('section', { class: 'card stack' }, h('h2', { class: 'card-title' }, emoji('👤'), 'Your account'),
      h('p', { class: 'muted' }, 'Signed in as ', h('strong', { text: session.user?.email || '' })),
      h('div', { class: 'row wrap' }, out)));
}
