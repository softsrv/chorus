// Claim 1.8 against a quest edited after the list was read: the done
// celebration announces the stars on the quest the done POST returns, not the
// stale listed quest. Booted through family-app-boot.mjs at #/m/m-1.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { click, walk } from './harness.mjs';
import { bootFamilyApp, FAMILY_MEMBER, familyQuest, familyRoutes, installFamilyBrowser, installFamilyFetch } from './family-app-boot.mjs';

let $app;
let installFetch;
beforeEach((t) => {
  ({ $app } = installFamilyBrowser());
  installFetch = (routes) => installFamilyFetch(t, routes);
});

const SAM = { ...FAMILY_MEMBER, points_percent: 140 };
const stars = (points) => ({ member_id: 'm-1', points, streak_bonus: 0 });
const listed = familyQuest('q-1', 'Wipe the table', { claimed_by: 'm-1', available: false, member_stars: [stars(5)] });
const classOf = (n) => (n.className || '').split(/\s+/);
const cheerText = () => walk(globalThis.document.body).findLast((n) => classOf(n).includes('cheer-card'))?.textContent;

const celebrate = async (edited) => {
  const routes = { ...familyRoutes({ members: [SAM], quests: [listed] }), 'POST /households/h-1/quests/q-1/done': () => [200, edited] };
  installFetch(routes);
  await bootFamilyApp('#/m/m-1');
  const btn = walk($app).find((n) => n.tagName === 'BUTTON' && n.textContent.startsWith('I did it!'));
  assert.ok(btn, 'the done button is drawn');
  await click(btn);
  return cheerText();
};

test('1.8: done celebrates the points the server returns after a grown-up raised them', async () => {
  assert.match(await celebrate({ ...listed, points: 9, member_stars: [stars(9)] }), /9 stars on the way once a grown-up checks!$/);
});

test('1.8: done shows the plain note when the server now gives this member no stars', async () => {
  assert.match(await celebrate({ ...listed, points: 0, member_stars: [stars(0)] }), /A grown-up will check it soon\.$/);
});

test('1.8: done shows the plain note when the server response has no entry for this member, even though the list had one', async () => {
  const other = { member_id: 'm-2', points: 9, streak_bonus: 0 };
  assert.match(await celebrate({ ...listed, member_stars: [other] }), /A grown-up will check it soon\.$/);
  assert.match(await celebrate({ ...listed, member_stars: [] }), /A grown-up will check it soon\.$/);
});
