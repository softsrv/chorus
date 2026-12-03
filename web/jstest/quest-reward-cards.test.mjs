// Claim 2.6 on the member's card: a non-event quest's notes are shown as-is,
// even when they look like a rewards list, with no reward list on the card.
// Booted through family-app-boot.mjs at the member route (#/m/<id>); the
// member has no PIN and the six loads are stubbed by familyRoutes.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { installFetch, walk } from './harness.mjs';
import { bootFamilyApp, familyRoutes, installFamilyBrowser } from './family-app-boot.mjs';

let $app;
beforeEach(() => {
  ({ $app } = installFamilyBrowser());
});

const NOTES = 'Wipe it down\n\nRewards:\n- x';
const quest = (extra) => ({
  id: 'q-1', name: 'Wipe the table', points: 5, repeat_days: 1, notes: NOTES, streak_bonus: 0, shareable: false, teamwork_bonus: 0,
  min_age: null, max_age: null, claimed_by: null, participants: [], awaiting_approval: false, available: true, available_at: null,
  event_start_date: null, event_end_date: null, event_state: 'none', event_done: false, ...extra,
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
const descBlocks = (card) => walk(card).filter((n) => classOf(n).includes('q-notes'));

test('2.5: an event card shows its description and each reward as its own list item, as text', async () => {
  const rewards = ['<b>x</b>', 'Pizza &amp; movie'];
  installFetch(familyRoutes({ quests: [event(`Clean the garage\n\nRewards:\n- ${rewards[0]}\n- ${rewards[1]}`)] }));
  await bootFamilyApp('#/m/m-1');
  const card = cardOf();
  assert.ok(card, 'the quest card is drawn');
  assert.deepEqual(descBlocks(card).map((n) => n.textContent), ['Clean the garage']);
  const lis = items(card);
  assert.equal(lis.length, 2);
  assert.deepEqual(rewardTexts(card), rewards, 'each reward text is exactly the reward');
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
  assert.equal(items(card).length, 1);
  assert.deepEqual(rewardTexts(card), ['Ice cream']);
});
