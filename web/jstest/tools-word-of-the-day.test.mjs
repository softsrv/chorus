// The Word of the Day card on the grown-ups Tools tab (web/app/js/tools.js),
// booted through family-app-boot.mjs. Who can be picked is the card's own
// decision over the birthdays list; the server's refusal of a kid with
// neither a birthday nor a word age is tested in Go.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { click, settle, submit, walk } from './harness.mjs';
import { bootFamilyApp, installFamilyBrowser, installFamilyFetch, familyRoutes, FAMILY_MEMBER } from './family-app-boot.mjs';

let $app;
let installFetch;

beforeEach((t) => {
  ({ $app } = installFamilyBrowser());
  installFetch = (routes) => installFamilyFetch(t, routes);
});

const hp = '/households/h-1';
const kid = (id, name) => ({ ...FAMILY_MEMBER, id, name });

// The closed set of one kid's states: birthday null or set, word age null or set.
const STATES = {
  both: { birthday: '2018-03-04', age: 8, word_age: 11 },
  birthdayOnly: { birthday: '2018-03-04', age: 8, word_age: null },
  wordAgeOnly: { birthday: null, age: null, word_age: 12 },
  neither: { birthday: null, age: null, word_age: null },
};
const MEMBERS = [kid('m-both', 'Bo'), kid('m-bday', 'Bea'), kid('m-word', 'Wren'), kid('m-none', 'Nia')];
const ITEMS = [['m-both', STATES.both], ['m-bday', STATES.birthdayOnly], ['m-word', STATES.wordAgeOnly], ['m-none', STATES.neither]]
  .map(([member_id, s]) => ({ member_id, ...s }));

const SETTINGS_OFF = { enabled: false, member_ids: [], points: 5, streak_bonus: 2 };

async function openTools(birthdays, settings = SETTINGS_OFF) {
  const calls = installFetch({
    ...familyRoutes({ members: MEMBERS }),
    [`GET ${hp}/word-of-the-day`]: () => [200, settings],
    [`GET ${hp}/family-members/birthdays`]: birthdays,
    [`PUT ${hp}/word-of-the-day`]: (req) => [200, { ...req.body }],
  });
  await bootFamilyApp('#/grownups/tools');
  return calls;
}

const picks = () => walk($app).filter((n) => n.tagName === 'BUTTON' && (n.className || '').split(/\s+/).includes('pick'));
const pick = (name) => picks().find((b) => b.textContent.includes(name));
const hintOf = (name) => pick(name).textContent.slice(name.length).replace('✓', '');
const missingNote = () => walk($app).find((n) => n.tagName === 'DIV' && /^Add a birthday or word age for /.test(n.textContent) && n.childNodes.length > 0);

test('a kid with a word age and no birthday is pickable, and the hint shows the word age', async () => {
  await openTools(() => [200, { items: ITEMS }]);
  assert.equal(pick('Wren').disabled, false);
  assert.match(hintOf('Wren'), /word age 12/);
  assert.doesNotMatch(pick('Wren').textContent, /needs a birthday/);
  assert.doesNotMatch(missingNote().textContent, /Wren/, 'not listed as missing');
});

test('the hint is the word age when set, else the real age from the birthday', async () => {
  await openTools(() => [200, { items: ITEMS }]);
  assert.match(hintOf('Bo'), /word age 11/);
  assert.doesNotMatch(hintOf('Bo'), /\bage 8\b/);
  assert.equal(pick('Bea').disabled, false);
  assert.match(hintOf('Bea'), /age 8/);
  assert.doesNotMatch(hintOf('Bea'), /word age/);
});

test('a kid with neither a birthday nor a word age is disabled and listed as missing', async () => {
  await openTools(() => [200, { items: ITEMS }]);
  const nia = pick('Nia');
  assert.equal(nia.disabled, true);
  assert.match(nia.textContent, /needs a birthday or word age/);
  assert.equal(nia.attributes['aria-pressed'], 'false', 'not picked');
  assert.match(missingNote().textContent, /Add a birthday or word age for Nia in the/);
});

test('only the both-null state is refused: each other state is pickable and unlisted', async () => {
  await openTools(() => [200, { items: ITEMS }]);
  const expected = { Bo: false, Bea: false, Wren: false, Nia: true };
  for (const [name, disabled] of Object.entries(expected)) assert.equal(pick(name).disabled, disabled, `${name} disabled`);
  const note = missingNote().textContent;
  assert.match(note, /for Nia in the/);
  for (const name of ['Bo', 'Bea', 'Wren']) assert.doesNotMatch(note, new RegExp(`\\b${name}\\b`));
});

test('a saved pick with neither a birthday nor a word age is disabled, not selected and not sent on save', async () => {
  const calls = await openTools(() => [200, { items: ITEMS }], { enabled: true, member_ids: ['m-both', 'm-none', 'm-word'], points: 5, streak_bonus: 2 });
  const nia = pick('Nia');
  assert.equal(nia.disabled, true);
  assert.equal(nia.attributes['aria-pressed'], 'false', 'saved but ineligible is not shown as picked');
  assert.match(missingNote().textContent, /for Nia in the/);
  click(nia); // a browser never fires this on a disabled button; the card refuses it anyway
  await settle();
  assert.equal(pick('Nia').attributes['aria-pressed'], 'false', 'a click cannot pick it');
  for (const name of ['Bo', 'Wren']) assert.equal(pick(name).attributes['aria-pressed'], 'true', `${name} stays picked`);
  await submit(walk($app).find((n) => n.tagName === 'FORM'));
  const puts = calls.filter((c) => c.method === 'PUT' && c.path === `${hp}/word-of-the-day`);
  assert.equal(puts.length, 1);
  assert.deepEqual(puts[0].body.member_ids, ['m-both', 'm-word'], 'the ineligible saved ID is not resubmitted');
});

test('when birthdays cannot load, every kid stays pickable and none is listed as missing', async () => {
  await openTools(() => [500, { error: { code: 'internal', message: 'Oops.' } }]);
  assert.equal(picks().length, MEMBERS.length);
  for (const b of picks()) {
    assert.equal(b.disabled, false);
    assert.doesNotMatch(b.textContent, /needs a birthday/);
  }
  assert.equal(missingNote(), undefined, 'no missing list');
});

test('when birthdays cannot load, saved picks stay selected and are sent on save', async () => {
  const calls = await openTools(() => [500, { error: { code: 'internal', message: 'Oops.' } }], { enabled: true, member_ids: ['m-none'], points: 5, streak_bonus: 2 });
  assert.equal(pick('Nia').disabled, false);
  assert.equal(pick('Nia').attributes['aria-pressed'], 'true');
  await submit(walk($app).find((n) => n.tagName === 'FORM'));
  const puts = calls.filter((c) => c.method === 'PUT' && c.path === `${hp}/word-of-the-day`);
  assert.deepEqual(puts.map((c) => c.body.member_ids), [['m-none']]);
});
