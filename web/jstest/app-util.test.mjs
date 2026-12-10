import { test } from 'node:test';
import assert from 'node:assert/strict';
import { AVATAR_BUDDIES, AVATAR_COLORS } from '../app/js/contract.gen.js';
import {
  BUDDIES, COLORS, ageRangeText, ageStars, earnsStars, agoText, defaultLook, emailLinkRoute, forMemberPlan, eventRestingText, eventWindowText, greeting, isEvent, historyText, lookFor, nextGoal, partitionQuests,
  parseAgeLimit, plural, questIcon, repeatText, rewardIcon, whenText,
} from '../app/js/util.js';

test('avatar helpers expose the generated choices in Go picker order', () => {
  assert.equal(BUDDIES, AVATAR_BUDDIES);
  assert.equal(COLORS, AVATAR_COLORS);
});

test('defaultLook is stable and drawn from the sets', () => {
  const a = defaultLook('01a23316-c78f-7aef-bd44-92b778becad1');
  assert.deepEqual(defaultLook('01a23316-c78f-7aef-bd44-92b778becad1'), a);
  assert.ok(BUDDIES.includes(a.buddy));
  assert.ok(COLORS.includes(a.color));
});

test('lookFor keeps valid saved choices and ignores unknown ones', () => {
  const id = 'm1';
  assert.deepEqual(lookFor(id, { buddy: '🐼', color: 'mint' }), { buddy: '🐼', color: 'mint' });
  assert.deepEqual(lookFor(id, { buddy: '<b>', color: 'red' }), defaultLook(id));
  assert.deepEqual(lookFor(id, null), defaultLook(id));
});

test('partitionQuests sorts by the server fields only', () => {
  const me = 'me';
  const qs = [
    { id: 'a', name: 'Avail low', points: 5, available: true },
    { id: 'b', name: 'Avail high', points: 20, available: true },
    { id: 'c', name: 'Too young', points: 9, available: true, ineligible_member_ids: [me] },
    { id: 'd', name: 'Mine', points: 1, available: false, claimed_by: me },
    { id: 'e', name: 'Shared with me', points: 1, available: false, claimed_by: 'other', participants: ['other', me] },
    { id: 'f', name: 'Theirs', points: 1, available: false, claimed_by: 'other' },
    { id: 'g', name: 'Resting late', points: 1, available: false, available_at: '2026-12-09T05:00:00Z' },
    { id: 'h', name: 'Resting soon', points: 1, available: false, available_at: '2026-12-02T05:00:00Z' },
  ];
  const p = partitionQuests(qs, me);
  assert.deepEqual(p.available.map((q) => q.id), ['b', 'a']);
  assert.deepEqual(p.leftOut.map((q) => q.id), ['c']);
  assert.deepEqual(p.mine.map((q) => q.id), ['d', 'e']);
  assert.deepEqual(p.taken.map((q) => q.id), ['f']);
  assert.deepEqual(p.resting.map((q) => q.id), ['h', 'g']);
});

test('partitionQuests hides quests that are just for another member', () => {
  const qs = [
    { id: 'mine', name: 'Math', points: 5, available: true, for_member_id: 'me' },
    { id: 'theirs', name: 'Math', points: 5, available: true, for_member_id: 'sib' },
    { id: 'theirs-held', name: 'Read', points: 5, available: false, claimed_by: 'sib', for_member_id: 'sib' },
    { id: 'anyone', name: 'Dishes', points: 5, available: true, for_member_id: null },
  ];
  const p = partitionQuests(qs, 'me');
  assert.deepEqual(p.available.map((q) => q.id).sort(), ['anyone', 'mine']);
  assert.deepEqual([...p.taken, ...p.resting, ...p.mine, ...p.leftOut].map((q) => q.id), []);
});

test('forMemberPlan keeps the edited quest with its kid and copies for the rest', () => {
  assert.deepEqual(forMemberPlan(null, []), { keep: null, copies: [] });
  assert.deepEqual(forMemberPlan('a', []), { keep: null, copies: [] });
  assert.deepEqual(forMemberPlan(null, ['a', 'b']), { keep: 'a', copies: ['b'] });
  assert.deepEqual(forMemberPlan('b', ['a', 'b', 'c']), { keep: 'b', copies: ['a', 'c'] });
  assert.deepEqual(forMemberPlan('z', ['a', 'a']), { keep: 'a', copies: [] });
});

test('questIcon and rewardIcon match the seeded library names', () => {
  assert.equal(questIcon('Do a load of laundry'), '🧺');
  assert.equal(questIcon('Load the dishwasher'), '🍽️');
  assert.equal(questIcon('Wash the car'), '🚗');
  assert.equal(questIcon('Vacuum the living room'), '🧹');
  assert.equal(questIcon('Clean the bathroom'), '🧽');
  assert.equal(questIcon('Something new'), '⭐');
  assert.equal(rewardIcon('Pizza night'), '🍕');
  assert.equal(rewardIcon('A mystery'), '🎁');
});

test('whenText speaks in days', () => {
  const now = new Date(2026, 11, 1, 10, 0);
  assert.equal(whenText('2026-12-01', now), 'today');
  assert.equal(whenText('2026-12-02', now), 'tomorrow');
  assert.match(whenText('2026-12-04', now), /^on [A-Z][a-z]+day$/);
  assert.match(whenText('2026-12-20', now), /^on /);
  assert.equal(whenText('', now), '');
  assert.equal(whenText('not a date', now), '');
});

test('agoText speaks in minutes, hours and days', () => {
  const now = new Date(2026, 11, 3, 18, 0);
  assert.equal(agoText(new Date(2026, 11, 3, 17, 59, 40).toISOString(), now), 'just now');
  assert.equal(agoText(new Date(2026, 11, 3, 17, 45).toISOString(), now), '15 min ago');
  assert.equal(agoText(new Date(2026, 11, 3, 15, 0).toISOString(), now), '3 hours ago');
  assert.equal(agoText(new Date(2026, 11, 2, 9, 0).toISOString(), now), 'yesterday');
  assert.equal(agoText(new Date(2026, 10, 30, 9, 0).toISOString(), now), '3 days ago');
});

test('nextGoal is the cheapest reward still out of reach', () => {
  const rewards = [{ id: 'x', cost: 300 }, { id: 'y', cost: 150 }, { id: 'z', cost: 20 }];
  const g = nextGoal(42, rewards);
  assert.equal(g.reward.id, 'y');
  assert.equal(g.needed, 108);
  assert.equal(g.ratio, 42 / 150);
  assert.equal(nextGoal(500, rewards), null);
  assert.equal(nextGoal(0, []), null);
});

test('small words', () => {
  assert.equal(plural(1, 'star'), '1 star');
  assert.equal(plural(3, 'star'), '3 stars');
  assert.equal(repeatText(1), 'Every day');
  assert.equal(repeatText(7), 'Every week');
  assert.equal(repeatText(30), 'Every month');
  assert.equal(repeatText(5), 'Every 5 days');
  assert.equal(greeting(new Date(2026, 0, 1, 8)), 'Good morning');
  assert.equal(greeting(new Date(2026, 0, 1, 22)), 'Nighty night');
  assert.equal(historyText({ kind: 'streak', reason: 'streak: Feed the cat 4' }), '4 in a row: Feed the cat');
  assert.equal(historyText({ kind: 'reward', reason: 'Redeemed: Pizza night' }), 'Got Pizza night');
  assert.equal(historyText({ kind: 'quest', reason: 'Feed the cat' }), 'Feed the cat');
});

test('emailLinkRoute maps emailed link paths to hash routes and keeps the token', () => {
  assert.deepEqual(emailLinkRoute('/verify-email', '?token=abc-123_'), { hash: '#/verify', token: 'abc-123_' });
  assert.deepEqual(emailLinkRoute('/reset-password', '?token=xyz'), { hash: '#/reset', token: 'xyz' });
  assert.deepEqual(emailLinkRoute('/forgot-password', ''), { hash: '#/forgot', token: '' });
  assert.deepEqual(emailLinkRoute('/verify-email', ''), { hash: '#/verify', token: '' });
  assert.equal(emailLinkRoute('/', '?token=abc'), null);
  assert.equal(emailLinkRoute('/toString', ''), null);
});

test('partitionQuests puts done events in done, but a completion being checked rests', () => {
  const ev = { event_start_date: '2031-12-20', event_end_date: '2031-12-20' };
  const qs = [
    { id: 'done', ...ev, event_done: true, available: false },
    { id: 'checking', ...ev, event_done: true, awaiting_approval: true, available: false },
    { id: 'stale', ...ev, event_done: false, completed_at: '2031-11-01T00:00:00Z', available: true },
    { id: 'held', ...ev, event_done: true, claimed_by: 'me', available: false },
  ];
  const p = partitionQuests(qs, 'me');
  assert.deepEqual(p.done.map((q) => q.id), ['done', 'held']);
  assert.deepEqual(p.resting.map((q) => q.id), ['checking']);
  assert.deepEqual(p.available.map((q) => q.id), ['stale']);
  assert.deepEqual(partitionQuests([], 'me').done, []);
});

test('event helpers name the window and the resting label from the server fields', () => {
  assert.equal(isEvent({ event_start_date: '2031-12-20' }), true);
  assert.equal(isEvent({ event_start_date: null }), false);
  assert.equal(isEvent(null), false);
  const range = { event_start_date: '2031-12-20', event_end_date: '2031-12-27' };
  assert.match(eventWindowText(range, '2031-12-01'), /^Dec 20 – 27$/);
  assert.doesNotMatch(eventWindowText({ event_start_date: '2031-12-20' }, '2031-12-01'), /–/);
  assert.equal(eventWindowText({ event_start_date: null }), '');
  assert.match(eventRestingText({ ...range, event_state: 'before' }, '2031-12-01'), /^Starts Dec 20$/);
  assert.match(eventRestingText({ ...range, event_state: 'ended' }, '2031-12-01'), /^Ended Dec 27$/);
  assert.equal(eventRestingText({ ...range, event_state: 'open' }, '2031-12-01'), '');
  assert.equal(eventRestingText(null), '');
});

test('ageRangeText names inclusive ranges and open sides', () => {
  assert.equal(ageRangeText(null, null), 'All ages');
  assert.equal(ageRangeText(undefined, undefined), 'All ages');
  assert.equal(ageRangeText(8, 12), 'Ages 8–12');
  assert.equal(ageRangeText(6, 6), 'Age 6');
  assert.equal(ageRangeText(10, null), 'Ages 10+');
  assert.equal(ageRangeText(null, 7), 'Up to age 7');
  assert.equal(ageRangeText(0, null), 'Ages 0+');
});

test('parseAgeLimit treats blank as no limit and rejects non-whole numbers', () => {
  assert.equal(parseAgeLimit(''), null);
  assert.equal(parseAgeLimit('  '), null);
  assert.equal(parseAgeLimit(undefined), null);
  assert.equal(parseAgeLimit('8'), 8);
  assert.equal(parseAgeLimit(' 12 '), 12);
  assert.equal(parseAgeLimit('0'), 0);
  assert.equal(parseAgeLimit('-1'), undefined);
  assert.equal(parseAgeLimit('7.5'), undefined);
  assert.equal(parseAgeLimit('eight'), undefined);
});

test('ageStars scales a set value by the member\'s points_percent, halves up', () => {
  assert.equal(ageStars(100, { points_percent: 100 }), 100);
  assert.equal(ageStars(100, { points_percent: 140 }), 140);
  assert.equal(ageStars(100, { points_percent: 220 }), 220);
  assert.equal(ageStars(15, { points_percent: 110 }), 17);
  assert.equal(ageStars(14, { points_percent: 110 }), 15);
  assert.equal(ageStars(100, { points_percent: 0 }), 0);
  // An older server without points_percent: the set value.
  assert.equal(ageStars(100, {}), 100);
  assert.equal(ageStars(undefined, { points_percent: 140 }), 0);
});

test('earnsStars is false only for a member at 0 percent', () => {
  assert.equal(earnsStars({ points_percent: 0 }), false);
  assert.equal(earnsStars({ points_percent: 100 }), true);
  assert.equal(earnsStars({}), true);
});
