// The Word of the Day age field on a kid's Edit sheet in the Family tab
// (web/app/js/word-age.js, called from memberSheet in grownups.js), booted
// through family-app-boot.mjs. The server owns the age rules; these tests
// check what the sheet shows and sends.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { click, submit, walk } from './harness.mjs';
import { bootFamilyApp, field, installFamilyBrowser, installFamilyFetch, familyRoutes, FAMILY_MEMBER, toastText } from './family-app-boot.mjs';

let $app;
let installFetch;

beforeEach((t) => {
  ({ $app } = installFamilyBrowser());
  installFetch = (routes) => installFamilyFetch(t, routes);
});

const hp = '/households/h-1';
const WORD_AGE = 'Word of the Day age (optional)';
const BIRTHDAY = 'Birthday (optional)';
const sheetNode = () => walk(document.body).filter((n) => n.tagName === 'DIALOG').at(-1);
const buttonEnding = (root, suffix) => walk(root).find((n) => n.tagName === 'BUTTON' && n.textContent.endsWith(suffix)) || null;
const editButtons = () => walk($app).filter((n) => n.tagName === 'BUTTON' && n.textContent === 'Edit');
const writes = (calls) => calls.filter((c) => c.method !== 'GET' && c.path !== '/auth/refresh');
const boxOf = (s) => field(s, WORD_AGE).querySelector('input');

async function openFamily({ wordAge = null, birthdays, putWordAge, hash = '#/grownups/family' } = {}) {
  const calls = installFetch({
    ...familyRoutes(),
    [`GET ${hp}/vacations`]: () => [200, { items: [] }],
    [`GET ${hp}/family-members/birthdays`]: birthdays || (() => [200, { items: [{ member_id: FAMILY_MEMBER.id, birthday: '2018-03-04', age: 8, word_age: wordAge }] }]),
    [`PUT ${hp}/family-members/m-1/birthday`]: (req) => [200, { member_id: 'm-1', birthday: req.body.birthday, age: req.body.birthday ? 8 : null, word_age: wordAge }],
    [`PUT ${hp}/family-members/m-1/word-age`]: putWordAge || ((req) => [200, { member_id: 'm-1', birthday: '2018-03-04', age: 8, word_age: req.body.word_age }]),
    [`PUT ${hp}/family-members/m-1`]: (req) => [200, { ...FAMILY_MEMBER, name: req.body.name }],
    [`POST ${hp}/family-members`]: (req) => [201, { ...FAMILY_MEMBER, id: 'm-new', name: req.body.name, points: 0 }],
  });
  await bootFamilyApp(hash);
  return calls;
}

async function openEdit(opts) {
  const calls = await openFamily({ ...opts, hash: '#/grownups/family/m-1' }); // Edit lives on the kid's own page
  await click(editButtons()[0]);
  return { calls, s: sheetNode() };
}

const errorOf = (s) => field(s, WORD_AGE).querySelector('.field-error').textContent;

test('the Edit sheet shows the stored word age, or an empty field, right after Birthday', async () => {
  let { s } = await openEdit({ wordAge: 10 });
  const box = boxOf(s);
  assert.equal(box.type, 'number');
  assert.equal(box.value, '10');
  assert.equal(box.min, 5);
  assert.equal(box.max, 18);
  const labels = walk(s).filter((n) => n.tagName === 'LABEL').map((n) => n.textContent);
  assert.equal(labels.indexOf(WORD_AGE), labels.indexOf(BIRTHDAY) + 1);

  ({ $app } = installFamilyBrowser());
  ({ s } = await openEdit({ wordAge: null }));
  assert.equal(boxOf(s).value, '');
});

test('a new kid\u2019s sheet has no word age field', async () => {
  const calls = await openFamily();
  await click(buttonEnding($app, 'Add a kid'));
  const s = sheetNode();
  assert.equal(field(s, WORD_AGE), null);
  field(s, 'Name').querySelector('input').value = 'Robin';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => c.path), [`${hp}/family-members`]);
});

test('a word age is sent only when it changes, and a clear sends null', async () => {
  let { calls, s } = await openEdit({ wordAge: 10 });
  await submit(s.querySelector('form'));
  assert.equal(writes(calls).length, 0, 'an unchanged word age is not sent');

  ({ $app } = installFamilyBrowser());
  ({ calls, s } = await openEdit({ wordAge: 10 }));
  boxOf(s).value = '12';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => [c.method, c.path, c.body]), [['PUT', `${hp}/family-members/m-1/word-age`, { word_age: 12 }]]);

  ({ $app } = installFamilyBrowser());
  ({ calls, s } = await openEdit({ wordAge: null }));
  boxOf(s).value = '7';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => c.body), [{ word_age: 7 }]);

  ({ $app } = installFamilyBrowser());
  ({ calls, s } = await openEdit({ wordAge: 10 }));
  boxOf(s).value = '';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => [c.path, c.body]), [[`${hp}/family-members/m-1/word-age`, { word_age: null }]]);
});

test('a set happens before the birthday write, a clear after it', async () => {
  let { calls, s } = await openEdit({ wordAge: null });
  boxOf(s).value = '9';
  field(s, BIRTHDAY).querySelector('input').value = '2017-06-01';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => c.path.split('/').at(-1)), ['word-age', 'birthday']);

  ({ $app } = installFamilyBrowser());
  ({ calls, s } = await openEdit({ wordAge: 10 }));
  boxOf(s).value = '';
  field(s, BIRTHDAY).querySelector('input').value = '2017-06-01';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => c.path.split('/').at(-1)), ['birthday', 'word-age']);
});

test('saving only a word age sends no birthday request', async () => {
  const { calls, s } = await openEdit({ wordAge: null });
  boxOf(s).value = '9';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => c.path.split('/').at(-1)), ['word-age']);
});

for (const [name, value, badInput] of [
  ['badInput (junk text)', '', true],
  ['below 5', '4', false],
  ['above 18', '19', false],
  ['non-whole', '7.5', false],
  ['negative', '-6', false],
]) {
  test(`out-of-range, non-whole and badInput word ages are refused and nothing is sent: ${name}`, async () => {
    const { calls, s } = await openEdit({ wordAge: 10 });
    const box = boxOf(s);
    box.value = value;
    // The Node DOM harness does not model native validity.
    box.validity = { badInput };
    await submit(s.querySelector('form'));
    assert.equal(writes(calls).length, 0);
    assert.match(errorOf(s), /whole number from 5 to 18/);
    assert.ok(s.open, 'the sheet stays open');
  });
}

test('a bad word age holds back a birthday change too', async () => {
  const { calls, s } = await openEdit({ wordAge: null });
  field(s, BIRTHDAY).querySelector('input').value = '2017-06-01';
  boxOf(s).value = '19';
  await submit(s.querySelector('form'));
  assert.equal(writes(calls).length, 0);
});

test('the boundary ages 5 and 18 are accepted', async () => {
  for (const age of [5, 18]) {
    ({ $app } = installFamilyBrowser());
    const { calls, s } = await openEdit({ wordAge: null });
    boxOf(s).value = String(age);
    await submit(s.querySelector('form'));
    assert.deepEqual(writes(calls).map((c) => c.body), [{ word_age: age }]);
  }
});

test('a server 422 on the word age shows on its field and the sheet stays open', async () => {
  const { s } = await openEdit({
    wordAge: null,
    putWordAge: () => [422, { error: { code: 'validation_failed', message: 'Check the fields.', fields: { word_age: 'must be between 5 and 18' } } }],
  });
  boxOf(s).value = '9';
  await submit(s.querySelector('form'));
  assert.match(errorOf(s), /must be between 5 and 18/);
  assert.ok(s.open);
  assert.doesNotMatch(toastText(), /Check the fields/);
});

test('any other failure of the word age write is a toast and leaves the sheet open', async () => {
  const { s } = await openEdit({ wordAge: null, putWordAge: () => [500, { error: { code: 'internal', message: 'Oops.' } }] });
  boxOf(s).value = '9';
  await submit(s.querySelector('form'));
  assert.ok(toastText().length > 0);
  assert.equal(errorOf(s), '');
  assert.ok(s.open);
});

test('a 422 with other fields still toasts when it is not about the word age', async () => {
  const { s } = await openEdit({
    wordAge: null,
    putWordAge: () => [422, { error: { code: 'validation_failed', message: 'Check the fields.', fields: { other: 'nope' } } }],
  });
  boxOf(s).value = '9';
  await submit(s.querySelector('form'));
  assert.ok(toastText().length > 0);
  assert.equal(errorOf(s), '');
});

test('when birthdays cannot load, the word age field is absent and nothing is sent', async () => {
  const { calls, s } = await openEdit({ birthdays: () => [500, { error: { code: 'internal', message: 'Oops.' } }] });
  assert.equal(field(s, WORD_AGE), null, 'no word age field');
  assert.equal(field(s, BIRTHDAY), null);
  await submit(s.querySelector('form'));
  assert.equal(writes(calls).length, 0);
});

test('after a partial save, restoring the original name and birthday on the open sheet sends both again', async () => {
  // Renamed and birthday cleared, then the word age clear fails (422): the
  // rename and birthday writes already took, so the sheet's record of what the
  // server holds is now name "Bo" and no birthday.
  let failClear = true;
  const { calls, s } = await openEdit({
    wordAge: 8,
    putWordAge: () => (failClear
      ? [422, { error: { code: 'validation_failed', message: 'Check the fields.', fields: { word_age: 'needs a birthday or a word age' } } }]
      : [200, { member_id: 'm-1', birthday: '2018-03-04', age: 8, word_age: null }]),
  });
  const nameBox = field(s, 'Name').querySelector('input');
  const birthdayBox = field(s, BIRTHDAY).querySelector('input');
  nameBox.value = 'Bo';
  birthdayBox.value = '';
  boxOf(s).value = '';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => [c.method, c.path.split('/').at(-1), c.body]), [
    ['PUT', 'm-1', { name: 'Bo' }],
    ['PUT', 'birthday', { birthday: null }],
    ['PUT', 'word-age', { word_age: null }],
  ]);
  assert.ok(s.open, 'the sheet stays open after the failed clear');

  // Retype the original name, birthday and word age; the word age is unchanged
  // from what the server holds, the name and birthday are not.
  failClear = false;
  calls.length = 0;
  nameBox.value = FAMILY_MEMBER.name;
  birthdayBox.value = '2018-03-04';
  boxOf(s).value = '8';
  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls).map((c) => [c.method, c.path.split('/').at(-1), c.body]), [
    ['PUT', 'm-1', { name: FAMILY_MEMBER.name }],
    ['PUT', 'birthday', { birthday: '2018-03-04' }],
  ]);
  assert.ok(!s.open, 'the sheet closes once everything saved');
});
