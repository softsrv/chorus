// Claim 2.6 on the member's card: a non-event quest's notes are shown as-is,
// even when they look like a rewards list, with no reward list on the card.
// Booted through family-app-boot.mjs at the member route (#/m/<id>); the
// member has no PIN and the six loads are stubbed by familyRoutes.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { click, installFetch, walk } from './harness.mjs';
import { bootFamilyApp, familyRoutes, installFamilyBrowser } from './family-app-boot.mjs';

let $app;
beforeEach(() => {
  ({ $app } = installFamilyBrowser());
});

const NOTES = 'Wipe it down\n\nRewards:\n- x';
const quest = (extra) => ({
  id: 'q-1', name: 'Wipe the table', points: 5, repeat_days: 1, notes: NOTES, streak_bonus: 0, shareable: false, teamwork_bonus: 0,
  min_age: null, max_age: null, claimed_by: null, participants: [], awaiting_approval: false, available: true, available_at: null,
  event_start_date: null, event_end_date: null, event_state: 'none', event_done: false, member_stars: [{ member_id: 'm-1', points: 5, streak_bonus: 0 }], ...extra,
});
const classOf = (n) => (n.className || '').split(/\s+/);

test('2.6: a non-event card shows its notes text as-is and no reward list', async () => {
  installFetch(familyRoutes({ quests: [quest()] }));
  await bootFamilyApp('#/m/m-1');
  const card = walk($app).find((n) => n.tagName === 'ARTICLE' && n.textContent.includes('Wipe the table'));
  assert.ok(card, 'the quest card is drawn');
  const notes = walk(card).filter((n) => classOf(n).includes('q-notes'));
  assert.equal(notes.length, 1);
  assert.equal(notes[0].textContent, NOTES);
  assert.equal(walk(card).filter((n) => classOf(n).includes('q-rewards') || n.tagName === 'LI').length, 0, 'no reward list');
});

// ── Claim 2.5: an event card splits its notes into a description and a gift list.
const event = (notes, extra) => quest({ notes, event_start_date: '2030-05-01', event_end_date: '2030-05-03', event_state: 'open', ...extra });
const cardOf = (name = 'Wipe the table') => walk($app).find((n) => n.tagName === 'ARTICLE' && n.textContent.includes(name));
const rewardTexts = (card) => walk(card).filter((n) => classOf(n).includes('q-reward-text')).map((n) => n.textContent);
const items = (card) => walk(card).filter((n) => n.tagName === 'LI');
// The rendered reward list: exactly one UL.q-rewards, and every LI of the card is a direct child of it.
const rewardList = (card) => {
  const uls = walk(card).filter((n) => n.tagName === 'UL' && classOf(n).includes('q-rewards'));
  assert.equal(uls.length, 1, 'exactly one reward list');
  assert.deepEqual(items(card), uls[0].children, 'every list item of the card is a direct child of the reward list, in order');
  return uls[0];
};
// What the reward list holds, read through its own direct children: [gift, text] per item.
const listedRewards = (ul) => ul.children.map((li) => {
  assert.equal(li.tagName, 'LI', 'only list items inside the reward list');
  assert.deepEqual(li.children.map((c) => c.tagName), ['SPAN', 'SPAN'].slice(0, li.children.length), 'item holds spans only');
  return [li.childNodes[0].textContent, li.children.at(-1).textContent];
});
const descBlocks = (card) => walk(card).filter((n) => classOf(n).includes('q-notes'));

test('2.5: an event card shows its description and each reward as its own list item, as text', async () => {
  const rewards = ['<b>x</b>', 'Pizza &amp; movie'];
  installFetch(familyRoutes({ quests: [event(`Clean the garage\n\nRewards:\n- ${rewards[0]}\n- ${rewards[1]}`)] }));
  await bootFamilyApp('#/m/m-1');
  const card = cardOf();
  assert.ok(card, 'the quest card is drawn');
  assert.deepEqual(descBlocks(card).map((n) => n.textContent), ['Clean the garage']);
  const ul = rewardList(card);
  const lis = ul.children;
  assert.equal(lis.length, 2);
  assert.deepEqual(listedRewards(ul), rewards.map((r) => ['🎁', r]), 'the list holds each reward, in order, as its own item');
  assert.deepEqual(rewardTexts(card), rewards, 'each reward text is exactly the reward');
  assert.deepEqual(lis.map((li) => li.children.at(-1).parentNode), lis, 'each reward text sits inside its own item');
  // the gift emoji is its own element, outside the reward's text node
  for (const li of lis) {
    assert.equal(li.childNodes[0].textContent, '🎁');
    assert.equal(li.childNodes.length, 2);
  }
  assert.equal(lis[0].textContent, '🎁<b>x</b>');
  // the reward is text: no element was made from the markup
  assert.equal(walk(card).filter((n) => n.tagName === 'B').length, 0);
  // the list and its items carry no inline style
  for (const n of [...walk(card).filter((x) => classOf(x).includes('q-rewards')), ...lis, ...walk(card).filter((x) => classOf(x).includes('q-reward-text'))]) {
    assert.deepEqual(n.style, {}, 'no inline style on the reward list');
  }
  const chip = walk(card).find((n) => classOf(n).includes('chip-star'));
  assert.equal(chip.textContent, '⭐5', 'the stars chip still shows the points');
});

test('2.5: an event with no rewards shows only its description', async () => {
  installFetch(familyRoutes({ quests: [event('Just the plan')] }));
  await bootFamilyApp('#/m/m-1');
  const card = cardOf();
  assert.deepEqual(descBlocks(card).map((n) => n.textContent), ['Just the plan']);
  assert.equal(walk(card).filter((n) => classOf(n).includes('q-rewards') || n.tagName === 'LI').length, 0);
});

test('2.5: an event with one reward and no description shows the list and no description block', async () => {
  installFetch(familyRoutes({ quests: [event('Rewards:\n- Ice cream')] }));
  await bootFamilyApp('#/m/m-1');
  const card = cardOf();
  assert.equal(descBlocks(card).length, 0, 'no q-notes div');
  const ul = rewardList(card);
  assert.equal(ul.children.length, 1);
  assert.deepEqual(listedRewards(ul), [['🎁', 'Ice cream']]);
  assert.deepEqual(rewardTexts(card), ['Ice cream']);
});

// ── Claims 1.6–1.8: the stars on a member's card come from the quest's member_stars.
const SAM = { id: 'm-1', name: 'Sam', points: 12, has_pin: false, points_percent: 140 };
const stars = (points, streak_bonus, member_id = 'm-1') => ({ member_id, points, streak_bonus });
const chipTexts = (card, cls) => walk(card).filter((n) => classOf(n).includes(cls)).map((n) => n.textContent);
const cheerText = () => walk(globalThis.document.body).findLast((n) => classOf(n).includes('cheer-card'))?.textContent;

test('1.6: the star chip shows the server points for this member, not another member\u2019s', async () => {
  // 5 points at Sam's 140% would round to 7 on the client; the server says 11, so only the entry can show 11.
  const q = quest({ points: 5, member_stars: [stars(9, 0, 'm-2'), stars(11, 0)] });
  installFetch(familyRoutes({ members: [SAM], quests: [q] }));
  await bootFamilyApp('#/m/m-1');
  assert.deepEqual(chipTexts(cardOf(), 'chip-star'), ['\u2b5011']);
});

test('1.6: no star chip for an adult at 0 percent or for a member with no entry', async () => {
  installFetch(familyRoutes({ members: [{ ...SAM, points_percent: 0 }], quests: [quest({ member_stars: [stars(0, 0)] })] }));
  await bootFamilyApp('#/m/m-1');
  assert.deepEqual(chipTexts(cardOf(), 'chip-star'), [], 'adult');
  installFetch(familyRoutes({ members: [SAM], quests: [quest({ member_stars: [stars(9, 1, 'm-2')] })] }));
  await bootFamilyApp('#/m/m-1');
  assert.deepEqual(chipTexts(cardOf(), 'chip-star'), [], 'no entry for the member');
});

test('1.7: the streak chip shows the server streak bonus, and none at 0 or without an entry', async () => {
  const chip = async (member_stars) => {
    installFetch(familyRoutes({ members: [SAM], quests: [quest({ streak_bonus: 3, member_stars })] }));
    await bootFamilyApp('#/m/m-1');
    return chipTexts(cardOf(), 'chip-coral');
  };
  // a streak bonus of 3 at Sam's 140% would round to 4 on the client; the server says 6.
  assert.deepEqual(await chip([stars(7, 6)]), ['\ud83d\udd25+6 streak bonus']);
  assert.deepEqual(await chip([stars(7, 0)]), []);
  assert.deepEqual(await chip([stars(7, 4, 'm-2')]), []);
  assert.deepEqual(await chip(undefined), []);
});

test('1.8: marking done celebrates the server points, or a plain note at 0 or without an entry', async () => {
  const celebration = async (member_stars) => {
    const q = quest({ available: false, claimed_by: 'm-1', member_stars });
    const routes = { ...familyRoutes({ members: [SAM], quests: [q] }), 'POST /households/h-1/quests/q-1/done': () => [200, q] };
    const calls = installFetch(routes);
    await bootFamilyApp('#/m/m-1');
    const btn = walk($app).find((n) => n.tagName === 'BUTTON' && n.textContent.startsWith('I did it!'));
    assert.ok(btn, 'the done button is drawn');
    await click(btn);
    assert.ok(calls.some((c) => c.method === 'POST' && c.path.endsWith('/quests/q-1/done')), 'done was sent');
    return cheerText();
  };
  assert.match(await celebration([stars(7, 0)]), /7 stars on the way once a grown-up checks!$/);
  assert.match(await celebration([stars(1, 0)]), /1 star on the way once a grown-up checks!$/);
  assert.match(await celebration([stars(0, 0)]), /A grown-up will check it soon\.$/);
  assert.match(await celebration([]), /A grown-up will check it soon\.$/);
});
