// The event quest form's description and reward rows (claims 2.2, 2.3, 2.4, 2.6,
// 2.7, 2.8): the family app's real app.js and grownups.js, booted through
// family-app-boot.mjs against a stub fetch. The request bodies are what the
// server's POST/PUT /quests accept (event_start_date / event_end_date absent,
// null or a date; notes one text).
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { AGE_STARS_HINT } from '../app/js/contract.gen.js';
import { click, installFetch, submit, walk } from './harness.mjs';
import { bootFamilyApp, check, field, familyRoutes, installFamilyBrowser, isHidden, toastText } from './family-app-boot.mjs';

let $app;
beforeEach(() => {
  ({ $app } = installFamilyBrowser());
});

const find = (root, pred) => walk(root).find((n) => pred(n)) || null;
const sheetNode = () => walk(document.body).filter((n) => n.tagName === 'DIALOG').at(-1);
const buttonEnding = (root, suffix) => find(root, (n) => n.tagName === 'BUTTON' && n.textContent.endsWith(suffix));
const eventBox = (s) => find(s, (n) => n.tagName === 'INPUT' && n.type === 'checkbox' && n.parentNode.textContent.startsWith('Special event'));
const textarea = (s) => find(s, (n) => n.tagName === 'TEXTAREA');
// A reward row is an input inside a div.reward-row (with its own Remove button) inside the 'Rewards (optional)' field.
const rewardBlocks = (s) => {
  const list = field(s, 'Rewards (optional)');
  assert.ok(list, 'the Rewards field is in the form');
  return walk(list).filter((n) => n.tagName === 'DIV' && (n.className || '').split(/\s+/).includes('reward-row'));
};
const rewardRows = (s) => rewardBlocks(s).map((row) => {
  assert.deepEqual(row.children.map((c) => c.getAttribute('aria-label')), ['Reward', 'Remove reward'], 'a row is its input then its Remove button');
  return row.children[0];
});
const removeButtons = (s) => rewardBlocks(s).map((row) => row.children[1]);
const rewardValues = (s) => rewardRows(s).map((n) => n.value);
const saved = (calls) => calls.filter((c) => c.method !== 'GET' && c.path.startsWith('/households/h-1/quests'));
const notesError = (s, label) => field(s, label).querySelector('.field-error').textContent;
const descriptionError = (s) => notesError(s, 'Description (optional)');
const assertNoNativeNotesCap = (s) => {
  assert.equal(textarea(s).maxLength, undefined);
  assert.equal(textarea(s).getAttribute('maxlength'), null);
};

const quest = (id, name, extra = {}) => ({
  id, name, points: 5, repeat_days: 1, notes: '', streak_bonus: 0, shareable: false, teamwork_bonus: 0, min_age: null, max_age: null,
  claimed_by: null, participants: [], awaiting_approval: false, available: true, available_at: null,
  event_start_date: null, event_end_date: null, event_state: 'none', event_done: false, ...extra,
});
const eventQuest = (notes, extra = {}) => quest('q-ev', 'Beach day', { event_start_date: '2031-12-20', event_end_date: '2031-12-22', event_state: 'open', notes, ...extra });

async function open(quests, label, extraRoutes = {}) {
  const calls = installFetch({
    ...familyRoutes({ quests }),
    'POST /households/h-1/quests': (req) => [201, { id: 'q-new', ...req.body }],
    'PUT /households/h-1/quests/q-ev': (req) => [200, { id: 'q-ev', ...req.body }],
    'PUT /households/h-1/quests/q-norm': (req) => [200, { id: 'q-norm', ...req.body }],
    ...extraRoutes,
  });
  await bootFamilyApp('#/grownups/quests');
  await click(label === 'New' ? buttonEnding($app, 'New quest') : find($app, (n) => n.tagName === 'BUTTON' && n.textContent === 'Edit'));
  return calls;
}

for (const [mode, quests] of [['New', []], ['Edit', [quest('q-norm', 'Feed the cat')]]]) {
  test(`${mode} quest shows the generated help under Stars`, async () => {
    await open(quests, mode);
    const stars = field(sheetNode(), 'Stars');
    assert.ok(stars, 'the Stars field is in the sheet');
    const help = stars.querySelector('.tiny.muted');
    assert.ok(help && !isHidden(help), 'Stars help is visible');
    assert.equal(help.textContent, AGE_STARS_HINT);
  });
}

// ── 2.2: add, edit and remove rows; one notes text, stars alongside ─────────
test('2.2: reward rows are added, edited and removed, and one notes text is sent with the stars', async () => {
  const calls = await open([], 'New');
  const s = sheetNode();
  field(s, 'Quest name').querySelector('input').value = 'Beach day';
  field(s, 'Stars').querySelector('input').value = '7';
  assert.equal(rewardRows(s).length, 0, 'no rows until it is an event');
  await check(eventBox(s));
  assert.ok(!isHidden(field(s, 'Rewards (optional)')) || rewardRows(s).length >= 1);
  assert.equal(rewardRows(s).length, 1, 'one empty row to start');

  await click(buttonEnding(s, 'Add a reward'));
  await click(buttonEnding(s, 'Add a reward'));
  assert.equal(rewardRows(s).length, 3);
  rewardRows(s)[0].value = 'Ice cream';
  rewardRows(s)[1].value = 'New towel';
  rewardRows(s)[2].value = 'Extra story';
  textarea(s).value = 'Bring sunscreen';
  // Remove the middle row.
  await click(removeButtons(s)[1]);
  assert.deepEqual(rewardValues(s), ['Ice cream', 'Extra story']);
  rewardRows(s)[1].value = 'Extra story!';

  await submit(s.querySelector('form'));
  const [req] = saved(calls);
  assert.equal(req.method, 'POST');
  assert.equal(req.body.notes, 'Bring sunscreen\n\nRewards:\n- Ice cream\n- Extra story!');
  assert.equal(req.body.points, 7);
  assert.equal(req.body.event_start_date, req.body.event_end_date, 'one day when the last day is blank');
  assert.deepEqual(Object.keys(req.body).filter((k) => /reward/i.test(k)), [], 'no reward field is sent');
});

test('2.2: an event with rows left empty sends the description alone', async () => {
  const calls = await open([], 'New');
  const s = sheetNode();
  field(s, 'Quest name').querySelector('input').value = 'Beach day';
  await check(eventBox(s));
  textarea(s).value = '  Just come  ';
  rewardRows(s)[0].value = '   ';
  await submit(s.querySelector('form'));
  assert.equal(saved(calls)[0].body.notes, 'Just come');
});

// ── 2.3: edit seeds description and rows, unchanged save is exact ───────────
const STORED = [
  ['Beach day\n\nRewards:\n- Ice cream\n- New towel', 'Beach day', ['Ice cream', 'New towel']],
  ['Rewards:\n- Only a gift', '', ['Only a gift']],
  ['Plain description', 'Plain description', []],
  ['Line one\nLine two\n\nRewards:\n- 🍕 Pizza', 'Line one\nLine two', ['🍕 Pizza']],
  ['Before\n\nRewards:\nstill talking\n\nAfter', 'Before\n\nRewards:\nstill talking\n\nAfter', []],
  // The form's own text for a description that ends like a rewards block.
  ['Plan\n\nRewards:\n- not a reward\n\nRewards:', 'Plan\n\nRewards:\n- not a reward', []],
];
for (const [notes, description, rows] of STORED) {
  test(`2.3: edit shows the description and rows, and an unchanged save sends the stored notes: ${JSON.stringify(notes)}`, async () => {
    const calls = await open([eventQuest(notes)], 'Edit');
    const s = sheetNode();
    assert.ok(eventBox(s).checked);
    assert.equal(textarea(s).value, description);
    assert.deepEqual(rewardValues(s).filter((v) => v !== ''), rows);
    await submit(s.querySelector('form'));
    const [req] = saved(calls);
    assert.equal(req.method, 'PUT');
    assert.equal(req.body.notes, notes);
  });
}

test('2.3: the description box holds only the description on edit', async () => {
  await open([eventQuest('Beach day\n\nRewards:\n- Ice cream\n- New towel')], 'Edit');
  const s = sheetNode();
  assert.equal(textarea(s).value, 'Beach day');
  assert.deepEqual(rewardValues(s), ['Ice cream', 'New towel']);
});

test('2.3: notes written elsewhere are normalised on the first save', async () => {
  const calls = await open([eventQuest('  Day out  \n\n\nRewards:\n-   Big   gift  \n- Small')], 'Edit');
  const s = sheetNode();
  assert.deepEqual(rewardValues(s).filter((v) => v !== ''), ['Big gift', 'Small']);
  await submit(s.querySelector('form'));
  assert.equal(saved(calls)[0].body.notes, 'Day out\n\nRewards:\n- Big gift\n- Small');
});

test('2.3: re-dating an event sends the new dates with the unchanged notes and age range', async () => {
  const calls = await open([eventQuest('Beach day\n\nRewards:\n- Ice cream', { min_age: 6, max_age: 12 })], 'Edit');
  const s = sheetNode();
  const endIn = field(s, 'Last day (optional)').querySelector('input');
  assert.equal(endIn.type, 'date');
  endIn.value = '2031-12-30';
  await submit(s.querySelector('form'));
  const { body } = saved(calls)[0];
  assert.deepEqual([body.event_start_date, body.event_end_date, body.min_age, body.max_age], ['2031-12-20', '2031-12-30', 6, 12]);
  assert.equal(body.notes, 'Beach day\n\nRewards:\n- Ice cream');
});

// ── 2.4: the 2000-character limit and a server 422 ──────────────────────────
const TOO_LONG = 'Description and rewards are too long: 2000 characters at most.';

async function fillEvent(s, description, rewards) {
  field(s, 'Quest name').querySelector('input').value = 'Beach day';
  await check(eventBox(s));
  textarea(s).value = description;
  for (let i = 1; i < rewards.length; i++) await click(buttonEnding(s, 'Add a reward'));
  rewards.forEach((r, i) => { rewardRows(s)[i].value = r; });
}

test('2.4: a description and rewards over 2000 characters are refused on the description field and nothing is sent', async () => {
  const calls = await open([], 'New');
  const s = sheetNode();
  // A short description; the length comes from the reward rows, as a user can type it.
  await fillEvent(s, 'Short', Array.from({ length: 25 }, (_, i) => `${i}`.padEnd(100, 'x')));
  await submit(s.querySelector('form'));
  assert.equal(saved(calls).length, 0);
  assert.equal(descriptionError(s), TOO_LONG);
  assert.ok(s.open);
});

test('2.4: exactly 2000 code points is sent, 2001 is not (emoji count once)', async () => {
  const head = 'D\n\nRewards:\n- '; // 14 characters
  const calls = await open([], 'New');
  const s = sheetNode();
  assertNoNativeNotesCap(s);
  const row = '😀'.repeat(2000 - head.length);
  await fillEvent(s, ' \u0085D\u00a0 ', [` ${row} `]);
  await submit(s.querySelector('form'));
  assert.equal(saved(calls).length, 1, 'at the limit');
  assert.equal(saved(calls)[0].body.notes, head + row);

  ({ $app } = installFamilyBrowser());
  const calls2 = await open([], 'New');
  const s2 = sheetNode();
  await fillEvent(s2, 'D', ['😀'.repeat(2001 - head.length)]);
  await submit(s2.querySelector('form'));
  assert.equal(saved(calls2).length, 0, 'one over');
  assert.equal(descriptionError(s2), TOO_LONG);
});

test('2.4: a server 422 on notes shows on the description field of an event', async () => {
  const calls = await open([], 'New', {
    'POST /households/h-1/quests': () => [422, { error: { code: 'validation_failed', message: 'Invalid input.', fields: { notes: 'notes: too long' } } }],
  });
  const s = sheetNode();
  await fillEvent(s, 'Short', ['Gift']);
  await submit(s.querySelector('form'));
  assert.equal(saved(calls).length, 1);
  assert.equal(descriptionError(s), 'notes: too long');
  assert.equal(toastText(), '');
});

// ── 2.6: a non-event quest is untouched ─────────────────────────────────────
const LOOKS_LIKE_REWARDS = 'Wipe it down\n\nRewards:\n- x';

test('3.5: plain quest notes are sent trimmed at the rune limit and refused one rune over', async () => {
  const calls = await open([], 'New');
  const s = sheetNode();
  field(s, 'Quest name').querySelector('input').value = 'Beach day';
  assertNoNativeNotesCap(s);
  const atLimit = '😀'.repeat(2000);
  textarea(s).value = `${atLimit}!`;
  await submit(s.querySelector('form'));
  assert.deepEqual(saved(calls), []);
  assert.equal(notesError(s, 'Notes (optional)'), 'Use at most 2000 characters.');
  assert.ok(s.open);

  textarea(s).value = ` \u0085${atLimit}\u00a0 `;
  await submit(s.querySelector('form'));
  assert.equal(saved(calls).length, 1);
  assert.equal(saved(calls)[0].body.notes, atLimit);
  assert.equal(notesError(s, 'Notes (optional)'), '');
});

test('2.6: a non-event quest with a Rewards: line has no reward rows and is saved with its notes unchanged', async () => {
  const calls = await open([quest('q-norm', 'Feed the cat', { notes: LOOKS_LIKE_REWARDS })], 'Edit');
  const s = sheetNode();
  assert.equal(textarea(s).value, LOOKS_LIKE_REWARDS);
  assert.equal(rewardRows(s).length, 0);
  assert.ok(isHidden(field(s, 'Rewards (optional)')));
  assert.ok(!eventBox(s).checked);
  assert.equal(field(s, 'Notes (optional)').querySelector('label').textContent, 'Notes (optional)');
  await submit(s.querySelector('form'));
  const [req] = saved(calls);
  assert.equal(req.body.notes, LOOKS_LIKE_REWARDS);
  assert.equal(req.body.event_start_date, null);
  assert.equal(req.body.event_end_date, null);
});

test('2.6: a non-event quest is not counted as having rewards on the admin row', async () => {
  installFetch(familyRoutes({ quests: [quest('q-norm', 'Feed the cat', { notes: LOOKS_LIKE_REWARDS })] }));
  await bootFamilyApp('#/grownups/quests');
  const sub = find($app, (n) => n.className === 'gi-sub').textContent;
  assert.match(sub, /Every day/);
  assert.doesNotMatch(sub, /🎁/);
});

// ── 2.7: turning Special event off and on ───────────────────────────────────
test('2.7: turning Special event off folds the rows into the text, on again splits them out', async () => {
  const stored = 'Beach day\n\nRewards:\n- Ice cream\n- New towel';
  const calls = await open([eventQuest(stored)], 'Edit');
  const s = sheetNode();
  await check(eventBox(s), false);
  assert.equal(textarea(s).value, stored);
  assert.equal(rewardRows(s).length, 0);
  assert.ok(isHidden(field(s, 'Rewards (optional)')));
  assert.equal(field(s, 'Notes (optional)').querySelector('label').textContent, 'Notes (optional)');

  await check(eventBox(s), true);
  assert.equal(textarea(s).value, 'Beach day');
  assert.deepEqual(rewardValues(s), ['Ice cream', 'New towel']);
  assert.ok(!isHidden(field(s, 'Rewards (optional)')));

  await check(eventBox(s), false);
  await submit(s.querySelector('form'));
  const { body } = saved(calls)[0];
  assert.equal(body.notes, stored, 'nothing typed is lost');
  assert.equal(body.event_start_date, null);
});

test('2.7: rows typed in the form are folded in when the switch goes off', async () => {
  const calls = await open([], 'New');
  const s = sheetNode();
  field(s, 'Quest name').querySelector('input').value = 'Beach day';
  await check(eventBox(s));
  textarea(s).value = 'Bring sunscreen';
  rewardRows(s)[0].value = 'Ice cream';
  await check(eventBox(s), false);
  assert.equal(textarea(s).value, 'Bring sunscreen\n\nRewards:\n- Ice cream');
  await submit(s.querySelector('form'));
  assert.equal(saved(calls)[0].body.notes, 'Bring sunscreen\n\nRewards:\n- Ice cream');
});

// 2.7: previewing Special event on an ordinary quest rewrites nothing. The split
// of notes into description + rows is lossy for text that only looks like a
// block, so an undone toggle must put the stored text back exactly.
const ORDINARY = [
  'Plan\n\nRewards:',
  'Rewards:',
  'Wipe it down\n\nRewards:\n- x',
  'Plan\n\nRewards:\n- not a reward\n\nRewards:',
  'Before\n\nRewards:\nstill talking\n\nAfter',
  'A\n\nRewards:\n-   spaced   out',
  'Plain notes',
];
for (const notes of ORDINARY) {
  test(`2.7: an ordinary quest's notes survive Special event on then off, saved unchanged: ${JSON.stringify(notes)}`, async () => {
    const calls = await open([quest('q-norm', 'Feed the cat', { notes })], 'Edit');
    const s = sheetNode();
    await check(eventBox(s), true);
    await check(eventBox(s), false);
    assert.equal(textarea(s).value, notes);
    assert.equal(rewardRows(s).length, 0);
    await submit(s.querySelector('form'));
    const [req] = saved(calls);
    assert.equal(req.method, 'PUT');
    assert.equal(req.body.notes, notes);
    assert.equal(req.body.event_start_date, null);
    assert.equal(req.body.event_end_date, null);
  });
}

test('2.7: rewards typed while Special event is on still fold back into an ordinary quest\'s notes', async () => {
  const calls = await open([quest('q-norm', 'Feed the cat', { notes: 'Plan\n\nRewards:' })], 'Edit');
  const s = sheetNode();
  await check(eventBox(s), true);
  rewardRows(s)[0].value = 'Ice cream';
  await check(eventBox(s), false);
  assert.equal(textarea(s).value, 'Plan\n\nRewards:\n- Ice cream');
  await submit(s.querySelector('form'));
  assert.equal(saved(calls)[0].body.notes, 'Plan\n\nRewards:\n- Ice cream');
});

test('2.7: text edited while Special event is on is folded back, not replaced by the stored text', async () => {
  const calls = await open([quest('q-norm', 'Feed the cat', { notes: 'Plan\n\nRewards:' })], 'Edit');
  const s = sheetNode();
  await check(eventBox(s), true);
  textarea(s).value = 'New plan';
  await check(eventBox(s), false);
  await submit(s.querySelector('form'));
  assert.equal(saved(calls)[0].body.notes, 'New plan');
});

// ── 2.8: the admin row's reward count ───────────────────────────────────────
test('2.8: the admin row of an event with rewards shows its count, singular for one', async () => {
  installFetch(familyRoutes({
    quests: [
      quest('two', 'Two gifts', { event_start_date: '2031-12-20', event_end_date: '2031-12-22', event_state: 'open', notes: 'x\n\nRewards:\n- a\n- b' }),
      quest('one', 'One gift', { event_start_date: '2031-12-20', event_end_date: '2031-12-22', event_state: 'open', notes: 'Rewards:\n- a' }),
      quest('none', 'No gifts', { event_start_date: '2031-12-20', event_end_date: '2031-12-22', event_state: 'open', notes: 'Just text' }),
    ],
  }));
  await bootFamilyApp('#/grownups/quests');
  const sub = (name) => find($app, (n) => n.tagName === 'DIV' && n.className === 'gi-body' && n.textContent.startsWith(name)).querySelector('.gi-sub').textContent;
  assert.match(sub('Two gifts'), /🎁 2 rewards/);
  assert.match(sub('One gift'), /🎁 1 reward(?!s)/);
  assert.match(sub('One gift'), /⭐ 5/, 'alongside the rest of the row');
  assert.doesNotMatch(sub('No gifts'), /🎁/);
});
