// Promise 1.2 from the kid's side: Done on a Word of the Day quest sends only
// the word Examine showed the kid, never the word of the quest the page last
// read. A poll (the member page's setInterval → reload) can replace the held
// quest's word without showing it; Done then shows the new word first and
// sends nothing. Done before Examine has shown the word likewise opens
// Examine and sends nothing. On 409 word_changed (a grown-up changed the
// kid's word age between Examine and the server's check) the page re-reads
// the quests, says so, and opens the new word; nothing is celebrated. An
// ordinary quest sends word null. Booted through family-app-boot.mjs at
// #/m/m-1.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { click, settle, walk } from './harness.mjs';
import { bootFamilyApp, familyQuest, familyRoutes, installFamilyBrowser, installFamilyFetch, toastText } from './family-app-boot.mjs';

let $app;
let polls;
beforeEach(() => {
  ({ $app } = installFamilyBrowser());
  polls = [];
  globalThis.setInterval = (fn) => { polls.push(fn); return polls.length; };
});

const word = (w) => ({ word: w, part_of_speech: 'adjective', definition: `means ${w}` });
const wotd = (w) => familyQuest('q-1', 'Word of the Day', { claimed_by: 'm-1', available: false, for_member_id: 'm-1', word_of_the_day: true, word: word(w) });
const classOf = (n) => (n.className || '').split(/\s+/);
const wordsShown = () => walk(globalThis.document.body).filter((n) => classOf(n).includes('wotd-word')).map((n) => n.textContent);
const lastText = (cls) => walk(globalThis.document.body).findLast((n) => classOf(n).includes(cls))?.textContent;
const pageButton = (prefix) => walk($app).find((n) => n.tagName === 'BUTTON' && n.textContent.includes(prefix));

// openMember boots the kid's page. Each GET of the quests returns the next of
// lists (the last repeats): the first read is the page load, the next a poll
// or a reload after an action.
async function openMember(t, lists, doneReply) {
  let reads = 0;
  const routes = {
    ...familyRoutes({ quests: [lists[0]] }),
    'GET /households/h-1/quests': () => [200, { items: [lists[Math.min(reads++, lists.length - 1)]], next_offset: null }],
    'POST /households/h-1/quests/q-1/done': doneReply,
  };
  const calls = installFamilyFetch(t, routes);
  await bootFamilyApp('#/m/m-1');
  const doneCalls = () => calls.filter((c) => c.method === 'POST' && c.path.endsWith('/quests/q-1/done'));
  return { doneCalls };
}

const examine = async () => {
  const btn = pageButton('Examine');
  assert.ok(btn, 'the Examine button is drawn');
  await click(btn);
};
const pressDone = async () => {
  const btn = pageButton('I did it!');
  assert.ok(btn, 'the done button is drawn');
  await click(btn);
};
const poll = async () => {
  assert.equal(polls.length, 1, 'the member page set one poll');
  await polls[0]();
  await settle();
};

test('1.2: Done after Examine sends the word Examine showed', async (t) => {
  const listed = wotd('brave');
  const { doneCalls } = await openMember(t, [listed], () => [200, { ...listed, claimed_by: null, available: false }]);
  await examine();
  assert.deepEqual(wordsShown(), ['brave']);
  await pressDone();
  const done = doneCalls();
  assert.equal(done.length, 1);
  assert.equal(done[0].body.word, 'brave');
  assert.equal(done[0].body.member_id, 'm-1');
  assert.match(lastText('cheer-card') || '', /grown-up/);
});

test('1.2: Done before Examine has shown the word opens Examine and sends nothing', async (t) => {
  const listed = wotd('brave');
  const { doneCalls } = await openMember(t, [listed], () => [200, { ...listed, claimed_by: null, available: false }]);
  await pressDone();
  assert.equal(doneCalls().length, 0, 'nothing is sent for a word the kid has not seen');
  assert.deepEqual(wordsShown(), ['brave'], 'the word is shown first');
  await pressDone();
  assert.equal(doneCalls().length, 1, 'once shown, Done sends');
  assert.equal(doneCalls()[0].body.word, 'brave');
});

test('1.2: a poll that brings a new word never lets Done send it unseen', async (t) => {
  const listed = wotd('brave');
  const { doneCalls } = await openMember(t, [listed, wotd('meticulous')], () => [200, { ...wotd('meticulous'), claimed_by: null, available: false }]);
  await examine();
  assert.deepEqual(wordsShown(), ['brave'], 'Examine shows word A');
  await poll(); // the held quest now carries word B; nothing shows it
  assert.deepEqual(wordsShown(), ['brave'], 'the poll does not show word B; the old Examine sheet is still open');
  await pressDone();
  assert.equal(doneCalls().length, 0, 'Done sends neither the unseen B nor anything else');
  assert.match(toastText(), /Your word changed! Here’s your new word\./);
  assert.equal(lastText('wotd-word'), 'meticulous', 'B is shown before any submit');
  assert.equal(lastText('cheer-card'), undefined, 'nothing is celebrated');
  await pressDone();
  assert.equal(doneCalls().length, 1, 'after B is shown, Done sends it');
  assert.equal(doneCalls()[0].body.word, 'meticulous');
});

test('1.2: word_changed re-reads the quests, says so and opens the new word, with no celebration', async (t) => {
  const conflict = () => [409, { error: { code: 'word_changed', message: 'Today’s word has changed.' } }];
  const { doneCalls } = await openMember(t, [wotd('brave'), wotd('meticulous')], conflict);
  await examine();
  await pressDone();
  const done = doneCalls();
  assert.equal(done.length, 1);
  assert.equal(done[0].body.word, 'brave');
  assert.match(toastText(), /Your word changed! Here’s your new word\./);
  assert.equal(lastText('wotd-word'), 'meticulous', 'the new word is shown');
  assert.equal(lastText('cheer-card'), undefined, 'nothing is celebrated');
});

test('1.2: an ordinary quest sends word null', async (t) => {
  const chore = familyQuest('q-1', 'Wipe the table', { claimed_by: 'm-1', available: false });
  const { doneCalls } = await openMember(t, [chore], () => [200, { ...chore, claimed_by: null }]);
  await pressDone();
  const done = doneCalls();
  assert.equal(done.length, 1);
  assert.equal(done[0].body.word, null);
});
