// Promise 1.2 from the kid's side: Done on a Word of the Day quest sends the
// word Examine showed, so the server can refuse to record another. On 409
// word_changed (a grown-up changed the kid's word age meanwhile) the page
// re-reads the quests, says so, and opens the new word; nothing is
// celebrated. An ordinary quest sends word null. Booted through
// family-app-boot.mjs at #/m/m-1.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { click, walk } from './harness.mjs';
import { bootFamilyApp, familyQuest, familyRoutes, installFamilyBrowser, installFamilyFetch, toastText } from './family-app-boot.mjs';

let $app;
beforeEach(() => {
  ({ $app } = installFamilyBrowser());
});

const word = (w) => ({ word: w, part_of_speech: 'adjective', definition: `means ${w}` });
const wotd = (w) => familyQuest('q-1', 'Word of the Day', { claimed_by: 'm-1', available: false, for_member_id: 'm-1', word_of_the_day: true, word: word(w) });
const classOf = (n) => (n.className || '').split(/\s+/);
const lastText = (cls) => walk(globalThis.document.body).findLast((n) => classOf(n).includes(cls))?.textContent;

async function pressDone(t, listed, doneReply, after = listed) {
  let reads = 0;
  const routes = {
    ...familyRoutes({ quests: [listed] }),
    'GET /households/h-1/quests': () => [200, { items: [reads++ === 0 ? listed : after], next_offset: null }],
    'POST /households/h-1/quests/q-1/done': doneReply,
  };
  const calls = installFamilyFetch(t, routes);
  await bootFamilyApp('#/m/m-1');
  const btn = walk($app).find((n) => n.tagName === 'BUTTON' && n.textContent.startsWith('I did it!'));
  assert.ok(btn, 'the done button is drawn');
  await click(btn);
  return calls.filter((c) => c.method === 'POST' && c.path.endsWith('/quests/q-1/done'));
}

test('1.2: Done on a Word of the Day quest sends the word Examine showed', async (t) => {
  const listed = wotd('brave');
  const done = await pressDone(t, listed, () => [200, { ...listed, claimed_by: null, available: false }]);
  assert.equal(done.length, 1);
  assert.equal(done[0].body.word, 'brave');
  assert.equal(done[0].body.member_id, 'm-1');
  assert.match(lastText('cheer-card') || '', /grown-up/);
});

test('1.2: word_changed re-reads the quests, says so and opens the new word, with no celebration', async (t) => {
  const conflict = () => [409, { error: { code: 'word_changed', message: 'Today’s word has changed.' } }];
  const done = await pressDone(t, wotd('brave'), conflict, wotd('meticulous'));
  assert.equal(done.length, 1);
  assert.equal(done[0].body.word, 'brave');
  assert.match(toastText(), /Your word changed! Here’s your new word\./);
  assert.equal(lastText('wotd-word'), 'meticulous', 'the new word is shown');
  assert.equal(lastText('cheer-card'), undefined, 'nothing is celebrated');
});

test('1.2: an ordinary quest sends word null', async (t) => {
  const chore = familyQuest('q-1', 'Wipe the table', { claimed_by: 'm-1', available: false });
  const done = await pressDone(t, chore, () => [200, { ...chore, claimed_by: null }]);
  assert.equal(done.length, 1);
  assert.equal(done[0].body.word, null);
});
