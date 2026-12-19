// Pure helpers: no DOM, no network, no storage. Unit tested in
// web/jstest/app-util.test.mjs.

import { AVATAR_BUDDIES as BUDDIES, AVATAR_COLORS as COLORS } from './contract.gen.js';
import { ROUTES } from './nav.js';

export { BUDDIES, COLORS };

// hash is a small, stable string hash (FNV-1a), so a member keeps the same
// default buddy and color on every device.
function hash(s) {
  let h = 0x811c9dc5;
  for (let i = 0; i < s.length; i += 1) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 0x01000193);
  }
  return h >>> 0;
}

export function defaultLook(memberId) {
  const h = hash(String(memberId));
  return { buddy: BUDDIES[h % BUDDIES.length], color: COLORS[(h >>> 8) % COLORS.length] };
}

// lookFor merges a saved look over the member's default, ignoring values that
// are not in the current sets.
export function lookFor(memberId, saved) {
  const look = defaultLook(memberId);
  if (saved && BUDDIES.includes(saved.buddy)) look.buddy = saved.buddy;
  if (saved && COLORS.includes(saved.color)) look.color = saved.color;
  return look;
}

const QUEST_ICONS = [
  [/laundry|cloth|fold|sock/i, '🧺'],
  [/\bcar\b/i, '🚗'],
  [/dish|plate|kitchen|wash(ing)? up/i, '🍽️'],
  [/dog|walk|puppy/i, '🐶'],
  [/cat\b|litter|kitty/i, '🐱'],
  [/fish|aquarium|tank/i, '🐠'],
  [/feed|pet\b|hamster|bunny|rabbit/i, '🐾'],
  [/\bbed\b|sheet|pillow/i, '🛏️'],
  [/trash|garbage|bin\b|recycl|rubbish/i, '🗑️'],
  [/home ?work|study|read|book|spelling/i, '📚'],
  [/piano|guitar|violin|music|practice|instrument/i, '🎹'],
  [/teeth|tooth|brush/i, '🪥'],
  [/bathroom|toilet|sink/i, '🧽'],
  [/bath|shower/i, '🛁'],
  [/mow|lawn|grass/i, '🌱'],
  [/plant|water|garden|flower|weed/i, '🪴'],
  [/leaf|leaves|rake|yard|snow/i, '🍂'],
  [/vacuum|sweep|mop|floor|dust/i, '🧹'],
  [/toy|room|tidy|clean up|pick up|declutter/i, '🧸'],
  [/table|dinner|lunch|breakfast|cook|bake/i, '🥄'],
  [/shoe|coat|backpack/i, '🎒'],
  [/window|mirror/i, '🪟'],
  [/grocer|shopping/i, '🛒'],
  [/exercise|run\b|sport|bike|swim/i, '🏃'],
];

export function questIcon(name) {
  for (const [re, icon] of QUEST_ICONS) if (re.test(name || '')) return icon;
  return '⭐';
}

const REWARD_ICONS = [
  [/pizza/i, '🍕'], [/ice ?cream|gelato|froyo/i, '🍦'], [/movie|film|cinema/i, '🎬'],
  [/screen|tablet|ipad|video|game|minecraft|tv/i, '🎮'], [/book/i, '📖'], [/park|zoo|outing|trip/i, '🎡'],
  [/candy|sweet|treat|chocolate|dessert|cookie/i, '🍬'], [/stay up|late|bedtime/i, '🌙'], [/money|\$|cash|allowance|dollar/i, '💰'],
  [/toy|lego/i, '🧸'], [/friend|sleepover|play ?date/i, '🏕️'], [/pick|choose|choice/i, '👑'], [/dinner|restaurant|breakfast|pancake/i, '🥞'],
];

export function rewardIcon(description) {
  for (const [re, icon] of REWARD_ICONS) if (re.test(description || '')) return icon;
  return '🎁';
}

// partitionQuests sorts the household's quests for one member, using only the
// server's fields: a special event the server calls done (and whose completion
// is no longer being checked) is done; a quest the
// member holds or shares is mine; an available quest is up for grabs unless
// the server's age check lists the member as ineligible; a quest someone else
// holds is taken; anything else is resting on its cooldown, or (for an event)
// not open yet, ended, or being checked. A quest that is just for another
// member (for_member_id) is left out entirely: this member never sees it.
export function partitionQuests(items, memberId) {
  const out = { mine: [], available: [], leftOut: [], taken: [], resting: [], done: [] };
  for (const q of items || []) {
    if (q.for_member_id && q.for_member_id !== memberId) continue;
    const onIt = q.claimed_by === memberId || (q.participants || []).includes(memberId);
    if (q.event_done && !q.awaiting_approval) out.done.push(q);
    else if (q.available) ((q.ineligible_member_ids || []).includes(memberId) ? out.leftOut : out.available).push(q);
    else if (onIt) out.mine.push(q);
    else if (q.claimed_by) out.taken.push(q);
    else out.resting.push(q);
  }
  out.available.sort((a, b) => b.points - a.points || a.name.localeCompare(b.name));
  out.resting.sort((a, b) => String(a.available_at || '').localeCompare(String(b.available_at || '')));
  return out;
}

// forMemberPlan turns the kids picked in the quest form into the writes to
// make. No pick: the quest (new or edited) is for anyone. With picks, each
// kid gets their own quest: an edited quest stays with its current kid when
// they are still picked (else the first pick), and every other pick gets a
// new copy. keep is the for_member_id of the created or edited quest.
export function forMemberPlan(current, picks) {
  const ids = [...new Set(picks || [])];
  if (ids.length === 0) return { keep: null, copies: [] };
  const keep = current && ids.includes(current) ? current : ids[0];
  return { keep, copies: ids.filter((id) => id !== keep) };
}

export function greeting(date = new Date()) {
  const h = date.getHours();
  if (h < 5) return 'Up late';
  if (h < 12) return 'Good morning';
  if (h < 17) return 'Good afternoon';
  if (h < 21) return 'Good evening';
  return 'Nighty night';
}

const DAY = 86400000;
const startOfDay = (d) => new Date(d.getFullYear(), d.getMonth(), d.getDate());

// whenText names a moment relative to now in kid words: 'today', 'tomorrow',
// 'on Tuesday' within a week, otherwise 'on Dec 5'. A bare YYYY-MM-DD is read
// as that local date.
export function whenText(value, now = new Date()) {
  if (!value) return '';
  const d = /^\d{4}-\d{2}-\d{2}$/.test(value)
    ? new Date(Number(value.slice(0, 4)), Number(value.slice(5, 7)) - 1, Number(value.slice(8, 10)))
    : new Date(value);
  if (Number.isNaN(d.getTime())) return '';
  const days = Math.round((startOfDay(d) - startOfDay(now)) / DAY);
  if (days <= 0) return 'today';
  if (days === 1) return 'tomorrow';
  if (days < 7) return `on ${d.toLocaleDateString(undefined, { weekday: 'long' })}`;
  return `on ${d.toLocaleDateString(undefined, { month: 'short', day: 'numeric' })}`;
}

// agoText names a past moment: 'just now', '5 min ago', '3 hours ago',
// 'yesterday', '4 days ago', then the date.
export function agoText(value, now = new Date()) {
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return '';
  const mins = Math.round((now - d) / 60000);
  if (mins < 1) return 'just now';
  if (mins < 60) return `${mins} min ago`;
  const hours = Math.round(mins / 60);
  const days = Math.round((startOfDay(now) - startOfDay(d)) / DAY);
  if (days === 0) return `${hours} hour${hours === 1 ? '' : 's'} ago`;
  if (days === 1) return 'yesterday';
  if (days < 7) return `${days} days ago`;
  return d.toLocaleDateString(undefined, { month: 'short', day: 'numeric' });
}

export function plural(n, one, many = `${one}s`) {
  return `${n} ${Math.abs(n) === 1 ? one : many}`;
}

// memberStars is this member's entry on a quest's member_stars: the stars
// ({ points, streak_bonus }) the server says the member earns for it, already
// scaled for the member's age. null when the quest has no entry for the member
// (a member added after the quest was read); the next reload brings it.
export function memberStars(q, member) {
  return (q?.member_stars || []).find((e) => e.member_id === member?.id) || null;
}

// earnsStars says whether a member earns stars at all: an adult (18 or
// more, points_percent 0) can still do quests but earns none.
export function earnsStars(member) {
  return member?.points_percent !== 0;
}

// nextGoal is the cheapest reward the member can't afford yet, with how far
// along they are, or null when they can afford everything (or there is
// nothing to save for).
export function nextGoal(points, rewards) {
  const ahead = (rewards || []).filter((r) => r.cost > points).sort((a, b) => a.cost - b.cost);
  if (!ahead.length) return null;
  const r = ahead[0];
  return { reward: r, needed: r.cost - points, ratio: r.cost === 0 ? 1 : Math.max(0, Math.min(1, points / r.cost)) };
}

export function repeatText(days) {
  if (days === 1) return 'Every day';
  if (days === 7) return 'Every week';
  if (days === 14) return 'Every 2 weeks';
  if (days >= 28 && days <= 31) return 'Every month';
  return `Every ${days} days`;
}

// ageRangeText names a quest's inclusive age range; null means no limit on
// that side, as the server sends it.
export function ageRangeText(min, max) {
  const lo = min ?? null;
  const hi = max ?? null;
  if (lo === null && hi === null) return 'All ages';
  if (lo !== null && hi !== null) return lo === hi ? `Age ${lo}` : `Ages ${lo}–${hi}`;
  return lo !== null ? `Ages ${lo}+` : `Up to age ${hi}`;
}

// parseAgeLimit reads an age box: blank is no limit (null), a whole number is
// the limit, and anything else is undefined (not a valid age).
export function parseAgeLimit(text) {
  const s = String(text ?? '').trim();
  if (s === '') return null;
  return /^\d{1,3}$/.test(s) ? Number(s) : undefined;
}

const CHEERS = [
  ['🎉', 'Woohoo!'], ['🌟', 'Superstar!'], ['🚀', 'Out of this world!'], ['🦸', 'Hero move!'],
  ['🏆', 'Champion!'], ['🌈', 'Amazing!'], ['💪', 'So strong!'], ['🥳', 'You did it!'],
];

export function cheer(seed = Math.random()) {
  return CHEERS[Math.floor(seed * CHEERS.length) % CHEERS.length];
}

// comboQuests is a combo's quests that still exist, in the household's quest
// order (a deleted quest drops out of every combo). A combo pays only while it
// links at least two, so `pays` says whether it can still earn a bonus.
export function comboQuests(combo, quests) {
  const ids = new Set(combo?.quest_ids || []);
  const linked = (quests || []).filter((q) => ids.has(q.id));
  return { quests: linked, pays: linked.length >= 2 };
}

export const historyIcon = (kind) => ({ quest: '✅', combo: '🔗', streak: '🔥', admin: '🎈', reward: '🎁' }[kind] || '⭐');

// historyText turns a points award into a kid-sized line.
export function historyText(award) {
  const r = award.reason || '';
  if (award.kind === 'streak') {
    const m = /^streak: (.*) (\d+)$/.exec(r);
    return m ? `${m[2]} in a row: ${m[1]}` : 'Streak bonus';
  }
  if (award.kind === 'combo') return `Combo: ${r}`;
  if (award.kind === 'reward') return r.replace(/^Redeemed: /, 'Got ');
  return r;
}

// ── Vacation dates ────────────────────────────────────────────────────────
// Vacation dates are household-local calendar days (YYYY-MM-DD). They are
// handled as plain dates in UTC so no browser time zone can shift them.
const YMD = /^(\d{4})-(\d{2})-(\d{2})$/;
const ymdToUTC = (s) => {
  const m = YMD.exec(s || '');
  return m ? Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])) : NaN;
};
const utcToYmd = (ms) => new Date(ms).toISOString().slice(0, 10);

// localToday is today's date in the household's time zone (the server judges
// "today or later" there), falling back to the device's date.
export function localToday(timeZone, now = new Date()) {
  try {
    const parts = new Intl.DateTimeFormat('en-US', { timeZone, year: 'numeric', month: '2-digit', day: '2-digit' }).formatToParts(now);
    const get = (t) => parts.find((p) => p.type === t)?.value;
    return `${get('year')}-${get('month')}-${get('day')}`;
  } catch {
    return utcToYmd(Date.UTC(now.getFullYear(), now.getMonth(), now.getDate()));
  }
}

export function addDays(ymd, n) {
  const ms = ymdToUTC(ymd);
  return Number.isNaN(ms) ? '' : utcToYmd(ms + n * DAY);
}

// tripDays counts a vacation's days, both ends included; 0 when unreadable
// or backwards.
export function tripDays(start, end) {
  const a = ymdToUTC(start);
  const b = ymdToUTC(end);
  if (Number.isNaN(a) || Number.isNaN(b) || b < a) return 0;
  return Math.round((b - a) / DAY) + 1;
}

// dateRangeText reads 'Dec 20 – 27', 'Dec 28 – Jan 3', or with years when the
// range leaves the current year: 'Dec 28, 2026 – Jan 3, 2027'.
export function dateRangeText(start, end, today = '') {
  const a = ymdToUTC(start);
  const b = ymdToUTC(end);
  if (Number.isNaN(a) || Number.isNaN(b)) return `${start} – ${end}`;
  const fmt = (ms, opts) => new Date(ms).toLocaleDateString(undefined, { timeZone: 'UTC', ...opts });
  const year = today.slice(0, 4);
  const withYear = start.slice(0, 4) !== year || end.slice(0, 4) !== year;
  if (withYear) return `${fmt(a, { month: 'short', day: 'numeric', year: 'numeric' })} – ${fmt(b, { month: 'short', day: 'numeric', year: 'numeric' })}`;
  if (start === end) return fmt(a, { month: 'short', day: 'numeric' });
  if (start.slice(5, 7) === end.slice(5, 7)) return `${fmt(a, { month: 'short', day: 'numeric' })} – ${fmt(b, { day: 'numeric' })}`;
  return `${fmt(a, { month: 'short', day: 'numeric' })} – ${fmt(b, { month: 'short', day: 'numeric' })}`;
}

// ── Special events ─────────────────────────────────────────────────────────
// A special event quest has household-local dates (event_start_date, and
// event_end_date equal to it for one day). The server decides state and done.
export const isEvent = (q) => Boolean(q && q.event_start_date);

// eventWindowText is the event's dates for a card: 'Dec 20' or 'Dec 20 – 27'.
export function eventWindowText(q, today = '') {
  if (!isEvent(q)) return '';
  return dateRangeText(q.event_start_date, q.event_end_date || q.event_start_date, today);
}

// eventRestingText labels an event resting outside its window: 'Starts Dec 20'
// before it opens, 'Ended Dec 27' after it closed, '' otherwise.
export function eventRestingText(q, today = '') {
  if (q?.event_state === 'before') return `Starts ${eventWindowText({ event_start_date: q.event_start_date }, today)}`;
  if (q?.event_state === 'ended') return `Ended ${eventWindowText({ event_start_date: q.event_end_date || q.event_start_date }, today)}`;
  return '';
}

// vacationStatus places a vacation against the household's today:
// { when: 'now' | 'soon' | 'past', text } with text for a chip.
export function vacationStatus(v, today) {
  if (v.end_date < today) return { when: 'past', text: 'Finished' };
  if (v.start_date <= today) {
    const left = tripDays(today, v.end_date);
    return { when: 'now', text: left === 1 ? 'Last day' : `Away now · ${left} days left` };
  }
  const until = tripDays(today, v.start_date) - 1;
  return { when: 'soon', text: until === 1 ? 'Starts tomorrow' : `Starts in ${until} days` };
}

// sortVacations puts the ones happening now first, then upcoming by start,
// then finished ones, most recent first.
export function sortVacations(items, today) {
  const rank = { now: 0, soon: 1, past: 2 };
  return (items || []).slice().sort((x, y) => {
    const a = vacationStatus(x, today).when;
    const b = vacationStatus(y, today).when;
    if (a !== b) return rank[a] - rank[b];
    return a === 'past' ? y.end_date.localeCompare(x.end_date) : x.start_date.localeCompare(y.start_date);
  });
}

// Emailed links land on real paths (so native apps can claim them as
// universal links). emailLinkRoute maps one to the app's hash route and the
// link's token ('' when it has none), or returns null for any other path.
const EMAIL_LINKS = { '/verify-email': ROUTES.verify, '/reset-password': ROUTES.reset, '/forgot-password': ROUTES.forgot };
export function emailLinkRoute(pathname, search) {
  const hash = Object.hasOwn(EMAIL_LINKS, pathname) ? EMAIL_LINKS[pathname] : null;
  if (!hash) return null;
  return { hash, token: new URLSearchParams(search).get('token') || '' };
}

// ── Event rewards in the notes text ───────────────────────────────────────────
// A special event's rewards live in the quest's notes (description) text:
//   Description
//
//   Rewards:
//   - reward 1
//   - reward 2
// formatQuestNotes writes it, parseQuestNotes splits it back without loss, and
// questNotesLength is the length the server will count (it stores the text
// trimmed with Go's strings.TrimSpace, so the text is trimmed the same way here).

// isGoSpace is Go's unicode.IsSpace (the set strings.TrimSpace trims); every
// member is a single UTF-16 unit. JavaScript's own \s differs (it holds U+FEFF
// and lacks U+0085), so it is not used.
const isGoSpace = (c) => c === 0x20 || (c >= 0x09 && c <= 0x0d) || c === 0x85 || c === 0xa0 || c === 0x1680
  || (c >= 0x2000 && c <= 0x200a) || c === 0x2028 || c === 0x2029 || c === 0x202f || c === 0x205f || c === 0x3000;

// goTrim is strings.TrimSpace.
export function goTrim(s) {
  let a = 0;
  let b = s.length;
  while (a < b && isGoSpace(s.charCodeAt(a))) a++;
  while (b > a && isGoSpace(s.charCodeAt(b - 1))) b--;
  return a === 0 && b === s.length ? s : s.slice(a, b);
}

// collapseSpace trims s and turns each run of whitespace inside it into one space.
function collapseSpace(s) {
  const t = goTrim(s);
  let out = '';
  let from = 0;
  let inRun = false;
  for (let i = 0; i < t.length; i++) {
    const space = isGoSpace(t.charCodeAt(i));
    if (space && !inRun) {
      out += `${t.slice(from, i)} `;
      inRun = true;
    } else if (!space && inRun) {
      from = i;
      inRun = false;
    }
  }
  return inRun ? out : out + t.slice(from);
}

// lineSpans is the one line splitter: the [start, end) of each line of t,
// split on \r\n, \n or a lone \r.
function lineSpans(t) {
  const spans = [];
  let start = 0;
  for (let i = 0; i < t.length; i++) {
    const c = t.charCodeAt(i);
    if (c !== 0x0a && c !== 0x0d) continue;
    spans.push([start, i]);
    if (c === 0x0d && t.charCodeAt(i + 1) === 0x0a) i++;
    start = i + 1;
  }
  spans.push([start, t.length]);
  return spans;
}

// findRewardsBlock finds the block that closes the (trimmed) text: a line that
// is exactly 'Rewards:', at the start or after a blank line, then only '- x'
// lines to the end. It returns { start, rows } (start is the offset of the
// 'Rewards:' line) or null. A block with no lines is allowed: it is how a
// description that itself looks like a block is told apart from one.
function findRewardsBlock(t) {
  const spans = lineSpans(t);
  const rows = [];
  let i = spans.length - 1;
  for (; i >= 0; i--) {
    const line = t.slice(spans[i][0], spans[i][1]);
    const row = line.startsWith('- ') ? collapseSpace(line.slice(2)) : '';
    if (row === '') break;
    rows.push(row);
  }
  if (i < 0 || t.slice(spans[i][0], spans[i][1]) !== 'Rewards:') return null;
  if (i > 0 && goTrim(t.slice(spans[i - 1][0], spans[i - 1][1])) !== '') return null;
  return { start: spans[i][0], rows: rows.reverse() };
}

// formatQuestNotes joins a description and reward rows into the notes text,
// already trimmed. Rows are trimmed, their whitespace runs collapsed, and
// empty ones dropped. With no rows the description stands alone, except that a
// description which itself ends like a rewards block gets an empty one after
// it, so parseQuestNotes reads it back as that description.
export function formatQuestNotes(description, rewards = []) {
  const desc = goTrim(description || '');
  const rows = (rewards || []).map(collapseSpace).filter((r) => r !== '');
  if (rows.length === 0) return findRewardsBlock(desc) ? `${desc}\n\nRewards:` : desc;
  return `${desc === '' ? '' : `${desc}\n\n`}Rewards:\n${rows.map((r) => `- ${r}`).join('\n')}`;
}

// parseQuestNotes splits notes text back into { description, rewards }.
export function parseQuestNotes(text) {
  const t = goTrim(text || '');
  const block = findRewardsBlock(t);
  if (!block) return { description: t, rewards: [] };
  return { description: goTrim(t.slice(0, block.start)), rewards: block.rows };
}

// runeLength counts Unicode code points, including one per surrogate pair.
export function runeLength(text) {
  let n = 0;
  for (const rune of text) n += 1;
  return n;
}

// questNotesLength is the length, in runes, of the notes the form would send.
export function questNotesLength(description, rewards = []) {
  return runeLength(formatQuestNotes(description, rewards));
}

// confirmWord is what a grown-up types to confirm removing a kid: the first
// word of their name, split where the server trims (Go's spaces, via goTrim
// and isGoSpace). A name the browser cannot show as typeable text (only
// format characters such as U+FEFF) falls back to the word "remove", so the
// kid can still be removed.
export function confirmWord(name) {
  const trimmed = goTrim(String(name || ''));
  let end = 0;
  while (end < trimmed.length && !isGoSpace(trimmed.charCodeAt(end))) end++;
  const word = trimmed.slice(0, end);
  return /[\p{L}\p{N}\p{S}]/u.test(word) ? word : 'remove';
}

// confirmWordMatches says whether what was typed is the kid's confirm word,
// ignoring case and the spaces around it. Empty input never matches.
export function confirmWordMatches(typed, name) {
  const norm = (s) => s.normalize('NFC').toLocaleLowerCase();
  const got = goTrim(String(typed || ''));
  return got !== '' && norm(got) === norm(confirmWord(name));
}
