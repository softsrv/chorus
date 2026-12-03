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
