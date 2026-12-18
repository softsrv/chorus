import { ApiError, api } from './api.js';
import { busy, emoji, h, mount } from './dom.js';
import { avatar, celebrate, confirmSheet, empty, errorText, look, loading, pinPad, sectionHead, sheet, toast } from './ui.js';
import { BUDDIES, COLORS, agoText, cheer, earnsStars, eventRestingText, eventWindowText, greeting, historyIcon, historyText, isEvent, localToday, memberStars, nextGoal, parseQuestNotes, partitionQuests, plural, questIcon, repeatText, rewardIcon, whenText } from './util.js';
import { memberBody, memberById, memberHeaders, store } from './store.js';
import { unlockMember } from './home.js';
import { ROUTES, go, route } from './nav.js';
import { LIMITS } from './contract.gen.js';

const POLL_MS = 45000;
let pollTimer = null;
let viewToken = 0;

export function stopMemberPolling() {
  clearInterval(pollTimer);
  pollTimer = null;
}

// memberView draws one kid's page. Everything it shows and sends belongs to
// that member; a later navigation makes it stale (viewToken), and a stale
// load never draws over the newer view.
export async function memberView(root, memberId) {
  stopMemberPolling();
  const token = ++viewToken;
  const member = memberById(memberId);
  if (!member) { go(ROUTES.home); return; }
  if (!store.memberPins.has(member.id) && !(await unlockMember(member))) { go(ROUTES.home); return; }
  if (token !== viewToken) return;

  const hid = store.household.id;
  const v = {
    member,
    pane: 'quests',
    quests: [],
    rewards: [],
    pending: [],
    history: null,
    upcoming: [],
    shown: new Map(), // quest id → the word Examine showed the kid (null: no word)
    stale: () => token !== viewToken || route().name !== 'm',
  };

  mount(root, h('div', { class: `page member-page theme-${look(member).color}` }, loading(`Getting ${member.name}’s quests…`)));

  const readQuests = async () => {
    const all = [];
    let offset = 0;
    for (let i = 0; i < 10 && offset !== null && offset !== undefined; i += 1) {
      const page = await api('GET', `/households/${hid}/quests?limit=${LIMITS.MAX_PAGE_SIZE}${offset ? `&offset=${offset}` : ''}`);
      all.push(...(page.items || []));
      offset = page.next_offset;
    }
    return all;
  };
  const readMembers = async () => {
    const res = await api('GET', `/households/${hid}/family-members`);
    store.members = res.items || [];
    const me = memberById(member.id);
    if (me) v.member = me;
    return me;
  };
  const readHistory = async () => {
    try {
      const res = await api('GET', `/households/${hid}/family-members/${member.id}/points-history?limit=15`, undefined, { headers: memberHeaders(member.id) });
      v.history = res.items || [];
    } catch (err) {
      v.history = v.history || [];
      if (!(err instanceof ApiError) || err.status !== 429) console.error(err);
    }
  };
  const readPending = async () => {
    try {
      const res = await api('GET', `/households/${hid}/family-members/${member.id}/reward-redemptions/pending`, undefined, { headers: memberHeaders(member.id) });
      v.pending = res.items || [];
    } catch (err) {
      if (!(err instanceof ApiError) || err.status !== 429) console.error(err);
    }
  };

  try {
    const [quests, rewards, me, upcoming] = await Promise.all([
      readQuests(),
      api('GET', `/households/${hid}/rewards`),
      readMembers(),
      api('GET', `/households/${hid}/family-members/${member.id}/upcoming-quests`).catch(() => ({ items: [] })),
      readHistory(),
      readPending(),
    ]);
    if (!me) { go(ROUTES.home); return; }
    v.quests = quests;
    v.rewards = (rewards.items || []).slice().sort((a, b) => a.cost - b.cost);
    v.upcoming = upcoming.items || [];
  } catch (err) {
    if (v.stale()) return;
    mount(root, h('div', { class: 'page narrow' }, empty('🙈', 'Oops!', errorText(err), h('button', { class: 'btn btn-grape', text: 'Try again', onclick: () => memberView(root, memberId) }))));
    return;
  }
  if (v.stale()) return;

  const draw = () => { if (!v.stale()) mount(root, page(v, actions)); };

  // reload re-reads what an action can change. Points only move when a
  // grown-up approves, so the history (a rate-limited read) is re-read only
  // when the total changed.
  const reload = async ({ pending = false } = {}) => {
    const before = v.member.points;
    const [quests] = await Promise.all([readQuests(), readMembers(), pending && readPending()]);
    v.quests = quests;
    const gained = v.member.points - before;
    if (gained !== 0) {
      await Promise.all([readHistory(), readPending()]);
      if (gained > 0 && !v.stale()) celebrate({ icon: '🌟', title: `+${gained} stars!`, text: 'A grown-up said yes!', theme: `theme-${look(v.member).color}` });
    }
    draw();
  };

  const run = async (button, fn) => busy(button, async () => {
    try {
      await fn();
    } catch (err) {
      toast(questErrorText(err), 'error');
    }
    await reload().catch((err) => toast(errorText(err), 'error'));
  });

  const actions = {
    draw,
    setPane: (p) => { v.pane = p; draw(); window.scrollTo({ top: 0, behavior: 'smooth' }); },
    accept: (q, btn) => run(btn, async () => {
      await api('POST', `/households/${hid}/quests/${q.id}/accept`, memberBody(member.id));
      toast(`${questIcon(q.name)} ${q.name} is yours! Finish it before bedtime.`, 'good');
    }),
    done: (q, btn) => run(btn, async () => {
      // The server's quest, not the listed one: a grown-up may have changed
      // its points since the list was read. A Word of the Day quest sends
      // only the word Examine showed (v.shown), never the word of the quest
      // the page last read: a poll can replace that without showing it. If
      // Examine has not shown this quest's current word, Done shows it first
      // and sends nothing; word_changed means a grown-up changed it after.
      let word = null;
      if (q.word_of_the_day) {
        const held = v.quests.find((x) => x.id === q.id) || q;
        const shown = v.shown.get(q.id);
        if (shown === undefined || shown !== (held.word?.word ?? null)) {
          if (shown !== undefined) toast(WORD_CHANGED_TEXT, 'error');
          showWord(held);
          return;
        }
        word = shown;
      }
      let updated;
      try {
        updated = await api('POST', `/households/${hid}/quests/${q.id}/done`, { ...memberBody(member.id), word });
      } catch (err) {
        if (!(err instanceof ApiError) || err.code !== 'word_changed') throw err;
        toast(questErrorText(err), 'error');
        await reload();
        const fresh = v.quests.find((x) => x.id === q.id);
        if (fresh && !v.stale()) showWord(fresh);
        return;
      }
      const [icon, title] = cheer();
      const stars = memberStars(updated, v.member)?.points || 0;
      celebrate({ icon, title, text: stars > 0 ? `${plural(stars, 'star')} on the way once a grown-up checks!` : 'A grown-up will check it soon.', theme: `theme-${look(v.member).color}` });
    }),
    abandon: async (q, btn) => {
      const ok = await confirmSheet({ title: 'Skip this quest?', message: `${q.name} will go back so someone else can pick it.`, yes: 'Yes, skip it', no: 'Keep it', theme: `theme-${look(v.member).color}` });
      if (ok) run(btn, () => api('POST', `/households/${hid}/quests/${q.id}/abandon`, memberBody(member.id)));
    },
    teamUp: (q, btn) => teamUpSheet(v, q, (target, targetPin) => run(btn, async () => {
      await api('POST', `/households/${hid}/quests/${q.id}/share`, { ...memberBody(member.id), target_member_id: target.id, target_pin: targetPin });
      celebrate({ icon: '🤝', title: 'Team up!', text: `${target.name} is on ${q.name} with you.`, theme: `theme-${look(v.member).color}` });
    })),
    redeem: async (r, btn) => {
      const ok = await confirmSheet({ title: `Get ${r.description}?`, message: `This asks a grown-up. If they say yes, it costs ${plural(r.cost, 'star')}.`, yes: 'Ask for it! 🎁', no: 'Not now', theme: `theme-${look(v.member).color}` });
      if (!ok) return;
      await busy(btn, async () => {
        try {
          await api('POST', `/households/${hid}/rewards/${r.id}/redeem`, memberBody(member.id));
          celebrate({ icon: rewardIcon(r.description), title: 'Wish sent!', text: 'A grown-up will take a look soon.', theme: `theme-${look(v.member).color}` });
        } catch (err) {
          toast(err.status === 422 ? 'Not enough stars yet. Keep questing!' : errorText(err), 'error');
        }
        await reload({ pending: true }).catch(() => {});
      });
    },
    editLook: () => lookSheet(v.member, (saved) => {
      const i = store.members.findIndex((x) => x.id === saved.id);
      if (i >= 0) store.members[i] = saved;
      v.member = saved;
      draw();
    }),
    switchMember: () => go(ROUTES.home),
    examine: (q) => showWord(q),
  };

  // showWord opens Examine on a quest's word and records it as the word the
  // kid was shown: the only word Done may send for that quest.
  function showWord(q) {
    v.shown.set(q.id, q.word?.word ?? null);
    wordSheet(q, `theme-${look(v.member).color}`);
  }

  draw();
  pollTimer = setInterval(() => {
    if (v.stale()) { stopMemberPolling(); return; }
    if (document.visibilityState === 'visible') reload().catch(() => {});
  }, POLL_MS);
}

const WORD_CHANGED_TEXT = 'Your word changed! Here’s your new word.';

function questErrorText(err) {
  if (err instanceof ApiError) {
    if (err.code === 'quest_taken') return 'Oops! Someone grabbed that one first.';
    if (err.code === 'age_restricted') return 'That quest is for a different age.';
    if (err.code === 'already_participant') return 'They’re already on this quest!';
    if (err.code === 'wrong_pin') return 'That secret code didn’t match.';
    if (err.code === 'word_changed') return WORD_CHANGED_TEXT;
    if (err.status === 404) return 'That quest’s day is over. It’s back in the pool.';
  }
  return errorText(err);
}

// ── Page ──────────────────────────────────────────────────────────────────
function page(v, a) {
  const m = v.member;
  const parts = partitionQuests(v.quests, m.id);
  const pendingByReward = new Set(v.pending.map((p) => p.reward_id));
  const others = store.members.filter((x) => x.id !== m.id).slice(0, 3);

  const tabs = [
    ['quests', '🗺️', 'Quests', parts.mine.length],
    ['shop', '🎁', 'Treasure', v.rewards.filter((r) => r.cost <= m.points && !pendingByReward.has(r.id)).length],
    ['story', '📖', 'My story', 0],
  ];
  const tabbar = h('nav', { class: 'tabbar', attrs: { role: 'tablist', 'aria-label': 'Sections' } },
    tabs.map(([id, icon, label, n]) => h('button', {
      type: 'button',
      onclick: () => a.setPane(id),
      attrs: { role: 'tab', 'aria-selected': String(v.pane === id) },
    }, emoji(icon), label, n > 0 && h('span', { class: 'dot', text: String(n) }))));

  return h('div', { class: `page member-page theme-${look(m).color}` },
    h('header', { class: 'member-top' },
      h('button', { class: 'switcher', type: 'button', onclick: a.switchMember, attrs: { 'aria-label': 'Switch family member' } },
        h('span', { class: 'stack-avatars' }, avatar(m, 's'), others.map((o) => avatar(o, 's'))),
        'Switch'),
      h('span', { class: 'spacer' })),
    hello(v, parts, a),
    h('div', { class: 'member-layout', dataset: { pane: v.pane } },
      h('div', { class: 'pane', dataset: { pane: 'quests' } }, questsPane(v, parts, a)),
      h('div', { class: 'side' },
        h('div', { class: 'pane', dataset: { pane: 'shop' } }, shopPane(v, pendingByReward, a)),
        h('div', { class: 'pane', dataset: { pane: 'story' } }, storyPane(v)))),
    tabbar);
}

function hello(v, parts, a) {
  const m = v.member;
  const goal = nextGoal(m.points, v.rewards);
  const tagline = parts.mine.length
    ? `You have ${plural(parts.mine.length, 'quest')} on the go!`
    : parts.available.length ? 'Ready for an adventure? Pick a quest!' : 'All caught up. You’re awesome!';
  const bar = h('span');
  requestAnimationFrame(() => requestAnimationFrame(() => { bar.style.width = `${Math.round((goal?.ratio ?? 1) * 100)}%`; }));
  const av = avatar(m, 'xl', 'wiggle');
  av.setAttribute('role', 'button');
  av.setAttribute('tabindex', '0');
  av.setAttribute('aria-label', 'Change my buddy');
  av.removeAttribute('aria-hidden');
  av.addEventListener('click', a.editLook);
  av.addEventListener('keydown', (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); a.editLook(); } });

  return h('section', { class: 'hello', attrs: { 'aria-label': `${m.name}’s stars` } },
    av,
    h('div', { class: 'hello-text' },
      h('span', { class: 'greet', text: `${greeting()},` }),
      h('h1', { text: `${m.name}!` }),
      h('span', { class: 'tagline', text: tagline })),
    h('div', { class: 'star-bank' },
      h('div', { class: 'star-pill' },
        h('span', { class: 'star-icon' }, emoji('⭐')),
        h('span', { class: 'num', text: String(m.points) }),
        h('span', { class: 'unit', text: m.points === 1 ? 'star' : 'stars' })),
      goal
        ? h('div', { class: 'goal' },
          h('span', { text: `${plural(goal.needed, 'more star')} to ${goal.reward.description} ${rewardIcon(goal.reward.description)}` }),
          h('div', { class: 'goal-bar', attrs: { role: 'progressbar', 'aria-valuemin': '0', 'aria-valuemax': String(goal.reward.cost), 'aria-valuenow': String(m.points) } }, bar))
        : v.rewards.length ? h('div', { class: 'goal' }, h('span', { text: 'You can get any treasure! 🏆' })) : null));
}

function questsPane(v, parts, a) {
  const nameOf = (id) => memberById(id)?.name || 'someone';
  const mine = parts.mine.map((q, i) => {
    const doneBtn = h('button', { class: 'btn btn-mint btn-big', type: 'button', text: 'I did it! ✅' });
    doneBtn.addEventListener('click', () => a.done(q, doneBtn));
    const skipBtn = h('button', { class: 'btn btn-ghost btn-small', type: 'button', text: 'Not today' });
    skipBtn.addEventListener('click', () => a.abandon(q, skipBtn));
    const teamBtn = q.shareable && store.members.length > 1 && h('button', { class: 'btn btn-soft btn-small', type: 'button' }, emoji('🤝'), 'Team up');
    if (teamBtn) teamBtn.addEventListener('click', () => a.teamUp(q, teamBtn));
    const examineBtn = q.word_of_the_day && h('button', { class: 'btn btn-sky', type: 'button', onclick: () => a.examine(q) }, emoji('🔍'), 'Examine');
    const team = (q.participants || []).filter((id) => id !== v.member.id).map(nameOf);
    return questCard(v.member, q, 'mine', i, [
      h('span', { class: 'chip chip-accent' }, emoji('🌙'), 'Finish by bedtime'),
      team.length > 0 && h('span', { class: 'chip chip-grape' }, emoji('🤝'), `with ${team.join(' & ')}`),
    ], [examineBtn, doneBtn, teamBtn, skipBtn]);
  });
  const avail = parts.available.map((q, i) => {
    const streak = memberStars(q, v.member)?.streak_bonus || 0;
    const btn = h('button', { class: 'btn btn-grape', type: 'button', text: 'Let’s do it!' });
    btn.addEventListener('click', () => a.accept(q, btn));
    return questCard(v.member, q, '', i, [
      q.word_of_the_day ? h('span', { class: 'chip chip-sky' }, emoji('📖'), 'A new word every day')
        : isEvent(q) ? eventChips(q) : h('span', { class: 'chip' }, emoji('🔁'), repeatText(q.repeat_days)),
      q.shareable && h('span', { class: 'chip chip-sky' }, emoji('🤝'), 'Team quest'),
      streak > 0 && h('span', { class: 'chip chip-coral' }, emoji('🔥'), `+${streak} streak bonus`),
    ], [btn]);
  });
  const resting = parts.resting.map((q, i) => questCard(v.member, q, 'resting', i, [
    isEvent(q) && eventChips(q),
    isEvent(q) && eventRestingText(q, today()) && h('span', { class: 'chip' }, emoji('💤'), eventRestingText(q, today())),
    !isEvent(q) && q.available_at && h('span', { class: 'chip' }, emoji('💤'), `Back ${whenText(q.available_at)}`),
    q.awaiting_approval && h('span', { class: 'chip chip-star' }, emoji('⏳'), 'Being checked'),
  ], []));
  const done = parts.done.map((q, i) => questCard(v.member, q, 'resting', i, [
    eventChips(q),
    h('span', { class: 'chip chip-mint' }, emoji('✅'), 'Done'),
  ], []));
  const taken = parts.taken.map((q, i) => questCard(v.member, q, 'resting', i, [
    h('span', { class: 'chip chip-grape' }, emoji('🏃'), `${nameOf(q.claimed_by)} is on it`),
  ], []));

  return [
    h('section', { class: 'stack' },
      sectionHead('My quests', parts.mine.length || null),
      mine.length ? h('div', { class: 'quest-list' }, mine) : empty('🎒', 'No quests yet today', parts.available.length ? 'Pick one below to get started!' : 'Check back soon for new ones.')),
    h('section', { class: 'stack' },
      sectionHead('Pick a quest', parts.available.length || null),
      avail.length ? h('div', { class: 'quest-list two' }, avail) : empty('🌈', 'All the quests are taken', 'New ones show up after midnight.')),
    done.length > 0 && h('section', { class: 'stack' },
      sectionHead('Done', done.length),
      h('div', { class: 'quest-list two' }, done)),
    resting.length + taken.length > 0 && h('details', { class: 'fold' },
      h('summary', { text: `Resting & taken (${resting.length + taken.length})` }),
      h('div', { class: 'quest-list two' }, taken, resting)),
  ];
}

const today = () => localToday(store.household?.timezone);

// eventChips marks a special event card: its label and its dates.
function eventChips(q) {
  return [
    h('span', { class: 'chip chip-sky' }, emoji('🎉'), 'Special event'),
    h('span', { class: 'chip' }, emoji('📅'), eventWindowText(q, today())),
  ];
}

// questNotes is the card's description and reward list. An event quest's
// notes hold both (see parseQuestNotes); any other quest's notes are shown as
// they are. Every reward goes in as text, with its gift emoji in a span of its own.
function questNotes(q) {
  if (!isEvent(q)) return q.notes && h('div', { class: 'q-notes', text: q.notes });
  const { description, rewards } = parseQuestNotes(q.notes);
  return [
    description && h('div', { class: 'q-notes', text: description }),
    rewards.length > 0 && h('ul', { class: 'q-rewards' },
      rewards.map((r) => h('li', {}, emoji('🎁'), h('span', { class: 'q-reward-text', text: r })))),
  ];
}

// wordSheet is the Examine card of a Word of the Day quest: today's word, its
// part of speech and meaning, set out like a dictionary entry. Open it only
// through showWord, which records the word shown as the one Done may send.
function wordSheet(q, theme) {
  const w = q.word;
  const body = w
    ? h('div', { class: 'wotd' },
      h('div', { class: 'wotd-entry' },
        h('span', { class: 'wotd-word', text: w.word }),
        h('span', { class: 'wotd-pos', text: w.part_of_speech })),
      h('p', { class: 'wotd-def', text: w.definition }),
      h('div', { class: 'wotd-task' }, emoji('🗣️'), h('span', { text: q.notes || 'Use this word in a sentence with an adult.' })))
    : h('div', { class: 'wotd' },
      h('p', { class: 'wotd-def', text: 'There’s no word for you today. Ask a grown-up to check your birthday in the Family tab.' }));
  sheet({ title: 'Word of the Day', body, theme, label: 'Word of the Day' });
}

function questCard(member, q, kind, i, chips, buttons) {
  const stars = memberStars(q, member);
  const card = h('article', { class: `quest ${kind}`.trim() },
    h('div', { class: 'q-icon' }, emoji(q.word_of_the_day ? '📖' : questIcon(q.name))),
    h('div', { class: 'q-body' },
      h('div', { class: 'q-name', text: q.name }),
      h('div', { class: 'q-meta' },
        earnsStars(member) && stars && h('span', { class: 'chip chip-star' }, emoji('⭐'), String(stars.points)),
        chips),
      questNotes(q)),
    buttons.filter(Boolean).length > 0 && h('div', { class: 'q-actions' }, buttons));
  card.style.animationDelay = `${Math.min(i, 8) * 60}ms`;
  return card;
}

function shopPane(v, pendingByReward, a) {
  const pts = v.member.points;
  const items = v.rewards.map((r, i) => {
    const isPending = pendingByReward.has(r.id);
    const ready = !isPending && pts >= r.cost;
    const bar = h('span');
    requestAnimationFrame(() => requestAnimationFrame(() => { bar.style.width = `${r.cost === 0 ? 100 : Math.min(100, Math.round((pts / r.cost) * 100))}%`; }));
    let btn;
    if (isPending) btn = h('button', { class: 'btn btn-soft btn-small', type: 'button', disabled: true, text: 'Waiting… ⏳' });
    else if (ready) {
      btn = h('button', { class: 'btn btn-sun btn-small', type: 'button', text: 'Get it! 🎁' });
      btn.addEventListener('click', () => a.redeem(r, btn));
    } else btn = h('button', { class: 'btn btn-soft btn-small', type: 'button', disabled: true, text: `${r.cost - pts} more ⭐` });
    const card = h('article', { class: `reward ${ready ? 'ready' : ''} ${isPending ? 'pending' : ''}`.trim() },
      h('div', { class: 'r-icon' }, emoji(rewardIcon(r.description))),
      h('div', { class: 'r-name', text: r.description }),
      h('div', { class: 'r-cost', text: `⭐ ${r.cost}` }),
      !isPending && !ready && h('div', { class: 'r-progress', attrs: { 'aria-hidden': 'true' } }, bar),
      btn);
    card.style.animationDelay = `${Math.min(i, 8) * 60}ms`;
    return card;
  });
  const orphanPending = v.pending.filter((p) => !v.rewards.some((r) => r.id === p.reward_id));
  return h('section', { class: 'stack' },
    sectionHead('Treasure shop', null, h('span', { class: 'chip chip-star' }, emoji('⭐'), `${pts} to spend`)),
    items.length ? h('div', { class: 'shop' }, items) : empty('🎁', 'The treasure chest is empty', 'Ask a grown-up to add some rewards!'),
    orphanPending.length > 0 && h('div', { class: 'upcoming' }, orphanPending.map((p) => h('div', { class: 'upcoming-item' }, emoji('⏳'), `Asked for ${p.description}`))));
}

function storyPane(v) {
  const hist = v.history || [];
  return [
    v.upcoming.length > 0 && h('section', { class: 'stack' },
      sectionHead('Coming up', null),
      h('div', { class: 'upcoming' }, v.upcoming.slice(0, 6).map((u) => h('div', { class: 'upcoming-item' },
        emoji(questIcon(u.quest_name)), h('span', { text: u.quest_name }),
        h('span', { class: 'when chip chip-sky', text: whenText(u.next_date) }))))),
    h('section', { class: 'stack' },
      sectionHead('My star story', null),
      hist.length
        ? h('div', { class: 'story' }, hist.map((aw) => h('div', { class: 'story-item' },
          h('span', { class: 's-icon' }, emoji(historyIcon(aw.kind))),
          h('div', {}, h('div', { class: 's-reason', text: historyText(aw) }), h('div', { class: 's-when', text: agoText(aw.earned_at) })),
          h('span', { class: `s-pts ${aw.points < 0 ? 'neg' : ''}`.trim(), text: `${aw.points > 0 ? '+' : ''}${aw.points} ⭐` }))))
        : empty('📖', 'Your story starts here', 'Finish a quest and your stars will show up here.')),
  ];
}

// ── Sheets ────────────────────────────────────────────────────────────────
// lookSheet lets a member pick a buddy and a color. The pick is only a
// preview until "Looks great!" saves it to the member's profile, so it is the
// same on every device; closing the sheet another way keeps the old look.
function lookSheet(member, onSaved) {
  let current = look(member);
  const preview = h('div', { class: 'look-preview' });
  const msg = h('div', { class: 'form-error hidden', attrs: { role: 'alert' } });
  const drawPreview = () => {
    preview.replaceChildren(avatar({ ...member, avatar: current }, 'l', 'wiggle'));
  };
  const buddies = h('div', { class: 'buddy-grid', attrs: { role: 'group', 'aria-label': 'Buddies' } });
  const colors = h('div', { class: 'color-row', attrs: { role: 'group', 'aria-label': 'Colors' } });
  const drawPickers = () => {
    buddies.replaceChildren(...BUDDIES.map((b) => h('button', { type: 'button', text: b, attrs: { 'aria-pressed': String(b === current.buddy), 'aria-label': `Buddy ${b}` }, onclick: () => { current = { ...current, buddy: b }; drawPreview(); drawPickers(); } })));
    colors.replaceChildren(...COLORS.map((c) => h('button', { type: 'button', class: `theme-${c}`, attrs: { 'aria-pressed': String(c === current.color), 'aria-label': `Color ${c}` }, onclick: () => { current = { ...current, color: c }; drawPreview(); drawPickers(); } })));
  };
  drawPreview();
  drawPickers();
  const save = h('button', { class: 'btn btn-grape', type: 'button', text: 'Looks great!' });
  save.addEventListener('click', () => busy(save, async () => {
    msg.classList.add('hidden');
    try {
      const saved = await api('PUT', `/households/${store.household.id}/family-members/${member.id}/avatar`,
        { buddy: current.buddy, color: current.color }, { headers: memberHeaders(member.id) });
      s.close();
      onSaved(saved);
    } catch (err) {
      msg.textContent = errorText(err, 'Couldn’t save your buddy. Try again!');
      msg.classList.remove('hidden');
    }
  }));
  const s = sheet({
    title: 'Pick your buddy',
    body: h('div', { class: 'stack' }, preview, buddies, h('h3', { text: 'Pick your color' }), colors, msg),
    actions: [save],
  });
}

function teamUpSheet(v, q, share) {
  const eligible = store.members.filter((m) => m.id !== v.member.id && !(q.participants || []).includes(m.id));
  const tooYoungOrOld = new Set(q.ineligible_member_ids || []);
  const s = sheet({
    title: 'Who’s helping?',
    theme: `theme-${look(v.member).color}`,
    body: eligible.length
      ? h('div', { class: 'picker-grid' }, eligible.map((m) => {
        const tile = h('button', { class: 'member-tile', type: 'button', disabled: tooYoungOrOld.has(m.id) },
          avatar(m, 'm'), h('span', { class: 'name', text: m.name }),
          tooYoungOrOld.has(m.id) && h('span', { class: 'tiny muted', text: 'Not their age' }));
        tile.addEventListener('click', async () => {
          s.close();
          let pin = '';
          if (m.has_pin) {
            pin = await pinPad({
              title: `${m.name}, want to help?`,
              subtitle: 'Type your secret code to join',
              hero: avatar(m, 'l', 'wiggle'),
              theme: `theme-${look(m).color}`,
              check: async (p) => {
                try {
                  await api('POST', `/households/${store.household.id}/family-members/${m.id}/verify`, { pin: p });
                  return true;
                } catch (err) {
                  if (err.code === 'wrong_pin') return 'Hmm, that’s not it. Try again!';
                  throw err;
                }
              },
            });
            if (pin === null) return;
          }
          share(m, pin);
        });
        return tile;
      }))
      : empty('🤷', 'Everyone’s already on it!', ''),
  });
}
