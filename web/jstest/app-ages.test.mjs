// Birthdays and quest age ranges in the family app's grown-ups corner
// (web/app/js/grownups.js), booted through family-app-boot.mjs. The server
// owns the age rules; these tests check what the corner shows and sends.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { click, installFetch, submit, walk } from './harness.mjs';
import { bootFamilyApp, field, installFamilyBrowser, familyRoutes, FAMILY_MEMBER, toastText } from './family-app-boot.mjs';

let $app;

beforeEach(() => {
  ({ $app } = installFamilyBrowser());
});

const hp = '/households/h-1';
const sheetNode = () => walk(document.body).filter((n) => n.tagName === 'DIALOG').at(-1);
const buttonEnding = (root, suffix) => walk(root).find((n) => n.tagName === 'BUTTON' && n.textContent.endsWith(suffix)) || null;
const editButtons = () => walk($app).filter((n) => n.tagName === 'BUTTON' && n.textContent === 'Edit');
const writes = (calls) => calls.filter((c) => c.method !== 'GET');
const BIRTHDAY = 'Birthday (optional)';

const quest = (id, name, extra = {}) => ({
  id, name, points: 5, repeat_days: 1, notes: '', streak_bonus: 0, shareable: false, teamwork_bonus: 0, min_age: null, max_age: null,
  ineligible_member_ids: [], claimed_by: null, participants: [], awaiting_approval: false, available: true, available_at: null,
  event_start_date: null, event_end_date: null, event_state: 'none', event_done: false, ...extra,
});

// ── birthdays on the Family tab ─────────────────────────────────────────────
async function openFamily({ birthday = '2018-03-04', age = 8, birthdays } = {}) {
  const calls = installFetch({
    ...familyRoutes(),
    [`GET ${hp}/vacations`]: () => [200, { items: [] }],
    [`GET ${hp}/family-members/birthdays`]: birthdays || (() => [200, { items: [{ member_id: FAMILY_MEMBER.id, birthday, age }] }]),
    [`PUT ${hp}/family-members/m-1/birthday`]: (req) => [200, { member_id: 'm-1', birthday: req.body.birthday, age: req.body.birthday ? 8 : null }],
    [`POST ${hp}/family-members`]: (req) => [201, { id: 'm-new', name: req.body.name, points: 0, has_pin: false }],
    [`PUT ${hp}/family-members/m-new/birthday`]: (req) => [200, { member_id: 'm-new', birthday: req.body.birthday, age: 5 }],
  });
  await bootFamilyApp('#/grownups/family');
  return calls;
}

test('each kid shows their age, or that no birthday is set', async () => {
  await openFamily();
  assert.match($app.textContent, /🎂 Age 8/);
  ({ $app } = installFamilyBrowser());
  await openFamily({ birthday: null, age: null });
  assert.match($app.textContent, /🎂 No birthday/);
});

test('editing a kid shows their birthday and sends it only when it changes', async () => {
  let calls = await openFamily();
  await click(editButtons()[0]);
  let s = sheetNode();
  const bday = field(s, BIRTHDAY).querySelector('input');
  assert.equal(bday.type, 'date');
  assert.equal(bday.value, '2018-03-04');
  await submit(s.querySelector('form'));
  assert.equal(writes(calls).length, 0, 'an unchanged birthday is not sent');

  ({ $app } = installFamilyBrowser());
  calls = await openFamily();
  await click(editButtons()[0]);
  s = sheetNode();
  field(s, BIRTHDAY).querySelector('input').value = '2017-06-01';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => [c.method, c.path, c.body]), [['PUT', `${hp}/family-members/m-1/birthday`, { birthday: '2017-06-01' }]]);
});

test('clearing a birthday sends null', async () => {
  const calls = await openFamily();
  await click(editButtons()[0]);
  const s = sheetNode();
  field(s, BIRTHDAY).querySelector('input').value = '';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => c.body), [{ birthday: null }]);
});

test('a birthday in the future is refused on the field and nothing is sent', async () => {
  const calls = await openFamily();
  await click(editButtons()[0]);
  const s = sheetNode();
  field(s, BIRTHDAY).querySelector('input').value = '2999-01-01';
  await submit(s.querySelector('form'));
  assert.equal(writes(calls).length, 0);
  assert.match(field(s, BIRTHDAY).textContent, /can’t be in the future/);
});

test('a server 422 on birthday shows on the field', async () => {
  const calls = await openFamily();
  calls.length = 0;
  installFetch({
    ...familyRoutes(),
    [`GET ${hp}/vacations`]: () => [200, { items: [] }],
    [`PUT ${hp}/family-members/m-1/birthday`]: () => [422, { error: { code: 'validation_failed', message: 'Check the fields.', fields: { birthday: 'must be a valid date (YYYY-MM-DD)' } } }],
  });
  await click(editButtons()[0]);
  const s = sheetNode();
  field(s, BIRTHDAY).querySelector('input').value = '2016-02-02';
  await submit(s.querySelector('form'));
  assert.match(field(s, BIRTHDAY).textContent, /must be a valid date/);
});

test('adding a kid with a birthday creates them, then sets the birthday on the new id', async () => {
  const calls = await openFamily();
  await click(buttonEnding($app, 'Add a kid'));
  const s = sheetNode();
  field(s, 'Name').querySelector('input').value = 'Robin';
  field(s, BIRTHDAY).querySelector('input').value = '2021-05-05';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => [c.method, c.path, c.body]), [
    ['POST', `${hp}/family-members`, { name: 'Robin' }],
    ['PUT', `${hp}/family-members/m-new/birthday`, { birthday: '2021-05-05' }],
  ]);
  assert.match(toastText(), /Welcome to the family, Robin/);
});

test('when birthdays cannot load, the row says so and the edit sheet leaves the birthday alone', async () => {
  const calls = await openFamily({ birthdays: () => [500, { error: { code: 'internal', message: 'Oops.' } }] });
  assert.match($app.textContent, /🎂 \?/);
  await click(editButtons()[0]);
  const s = sheetNode();
  assert.equal(field(s, BIRTHDAY), null, 'no birthday field');
  await submit(s.querySelector('form'));
  assert.equal(writes(calls).length, 0);
});

// ── age ranges on quests ────────────────────────────────────────────────────
async function openQuests(quests = []) {
  const calls = installFetch({
    ...familyRoutes({ quests }),
    [`GET ${hp}/combos`]: () => [200, { items: [] }],
    [`POST ${hp}/quests`]: (req) => [201, { id: 'q-new', ...req.body }],
    [`PUT ${hp}/quests/q-1`]: (req) => [200, { id: 'q-1', ...req.body }],
  });
  await bootFamilyApp('#/grownups/quests');
  return calls;
}
const ageInputs = (s) => ['Youngest age', 'Oldest age'].map((l) => field(s, l).querySelector('input'));

test('a new quest sends the typed age range, and blanks as no limit', async () => {
  let calls = await openQuests();
  await click(buttonEnding($app, 'New quest'));
  let s = sheetNode();
  field(s, 'Quest name').querySelector('input').value = 'Mow the lawn';
  const [lo, hi] = ageInputs(s);
  lo.value = '10';
  hi.value = '';
  await submit(s.querySelector('form'));
  let [req] = writes(calls);
  assert.equal(req.body.min_age, 10);
  assert.equal(req.body.max_age, null);

  ({ $app } = installFamilyBrowser());
  calls = await openQuests();
  await click(buttonEnding($app, 'New quest'));
  s = sheetNode();
  field(s, 'Quest name').querySelector('input').value = 'Feed the cat';
  await submit(s.querySelector('form'));
  [req] = writes(calls);
  assert.equal(req.body.min_age, null);
  assert.equal(req.body.max_age, null);
});

test('a youngest age above the oldest, or a non-whole age, is refused and nothing is sent', async () => {
  const calls = await openQuests();
  await click(buttonEnding($app, 'New quest'));
  const s = sheetNode();
  field(s, 'Quest name').querySelector('input').value = 'Dishes';
  const [lo, hi] = ageInputs(s);
  lo.value = '12';
  hi.value = '8';
  await submit(s.querySelector('form'));
  assert.equal(writes(calls).length, 0);
  assert.match(field(s, 'Oldest age').textContent, /can’t be below the youngest/);

  lo.value = '7.5';
  hi.value = '';
  await submit(s.querySelector('form'));
  assert.equal(writes(calls).length, 0);
  assert.match(field(s, 'Youngest age').textContent, /whole number/);
});

test('editing shows the stored range and a server 422 lands on its field', async () => {
  const calls = await openQuests([quest('q-1', 'Mow the lawn', { min_age: 8, max_age: 12 })]);
  await click(editButtons()[0]);
  const s = sheetNode();
  assert.deepEqual(ageInputs(s).map((n) => n.value), ['8', '12']);
  installFetch({
    [`PUT ${hp}/quests/q-1`]: () => [422, { error: { code: 'validation_failed', message: 'Check the fields.', fields: { max_age: 'Minimum age can\'t be above the maximum age.' } } }],
  });
  await submit(s.querySelector('form'));
  assert.match(field(s, 'Oldest age').textContent, /Minimum age/);
  assert.ok(calls.length > 0);
});

test('the quest row names the age range and the kids outside it', async () => {
  await openQuests([
    quest('q-1', 'Mow the lawn', { min_age: 10, max_age: null, ineligible_member_ids: ['m-1'] }),
    quest('q-2', 'Feed the cat'),
  ]);
  assert.match($app.textContent, /🎂 Ages 10\+ \(not Sam\)/);
  assert.equal(($app.textContent.match(/🎂/g) || []).length, 1, 'an all-ages quest shows no range');
});
