import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  BUDDIES, COLORS, agoText, defaultLook, emailLinkRoute, greeting, historyText, lookFor, nextGoal, partitionQuests,
  plural, questIcon, repeatText, rewardIcon, whenText,
} from '../app/js/util.js';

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
