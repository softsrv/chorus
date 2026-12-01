// Unit tests for the Family tab's handling of an admin PIN refusal that answers
// late (claim 2.4): a superseded read or write still locks the tab when the
// refusal invalidated the PIN the tab holds, and never when that PIN was
// already replaced by a newer unlock.
// Run: make test-js

import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import {
  installBrowser, installFetch, loadApp, settle, walk, buttons, click, submit,
} from './harness.mjs';

const H = 'h1';
const HP = `/households/${H}`;
const MEMBERS = [
  { id: 'm-maya', household_id: H, name: 'Maya', has_pin: false, points: 0 },
  { id: 'm-leo', household_id: H, name: 'Leo', has_pin: false, points: 0 },
];
const vacation = (id, start, end, memberIds) => ({ id, start_date: start, end_date: end, member_ids: memberIds, created_at: '2026-01-01T00:00:00Z' });
const err = (status, code, message = code) => [status, { error: { code, message } }];

let env;
let srv;
let calls;

beforeEach(() => {
  env = installBrowser();
  sessionStorage.setItem('chorus.refresh_token', 'rt');
  srv = {
    adminPin: '9999',
    vacations: [vacation('v1', '2026-12-01', '2026-12-02', ['m-maya'])],
    // The next answer to a vacations or birthdays read, as the server gives it.
    refuse: { vacations: false, birthdays: false },
  };
  const routes = {
    'POST /auth/refresh': () => [200, {
      access_token: 'at', refresh_token: 'rt',
      user: { id: 'u1', email: 'p@example.com', display_name: 'Parent', email_verified: true },
    }],
    'GET /households': () => [200, { items: [{ id: H, name: 'Home', timezone: 'UTC', role: 'admin' }] }],
    [`GET ${HP}/admin-pin`]: () => [200, { set: true }],
    [`POST ${HP}/admin-pin/verify`]: (q) => (q.body.pin === srv.adminPin ? [204, null] : err(403, 'wrong_pin', 'Wrong PIN.')),
    [`GET ${HP}/quests`]: () => [200, { items: [], next_offset: null }],
    [`GET ${HP}/combos`]: () => [200, { items: [] }],
    'GET /quest-library': () => [200, { items: [] }],
    [`GET ${HP}/quests/pending`]: () => [200, { items: [] }],
    [`GET ${HP}/reward-redemptions/pending`]: () => [200, { items: [] }],
    [`GET ${HP}/family-members`]: () => [200, { items: MEMBERS }],
    [`GET ${HP}/family-members/birthdays`]: () => (srv.refuse.birthdays ? err(403, 'wrong_pin', 'Wrong PIN.') : [200, { items: [] }]),
    [`GET ${HP}/vacations`]: () => (srv.refuse.vacations ? err(403, 'wrong_pin', 'Wrong PIN.') : [200, { items: srv.vacations }]),
    [`POST ${HP}/vacations`]: (q) => {
      const v = vacation('v-new', q.body.start_date, q.body.end_date, q.body.member_ids);
      srv.vacations = [...srv.vacations, v];
      return [201, v];
    },
    [`DELETE ${HP}/vacations/v1`]: () => { srv.vacations = srv.vacations.filter((v) => v.id !== 'v1'); return [204, null]; },
  };
  calls = installFetch(routes);
});

const text = () => env.$app.textContent;
const locked = () => assert.match(text(), /Enter the admin PIN to manage the family\./);
const hasVacationsCard = () => walk(env.$app).some((n) => n.tagName === 'H3' && n.textContent === 'Vacations');
const card = () => walk(env.$app).find((n) => n.tagName === 'H3' && n.textContent === 'Vacations').parentNode;
const form = () => walk(card()).find((n) => n.tagName === 'FORM');
const rows = () => walk(card()).filter((n) => n.tagName === 'LI');
const input = (name) => walk(form()).find((n) => n.tagName === 'INPUT' && n.name === name);
const memberBox = (name) => walk(form()).find((n) => n.tagName === 'LABEL' && n.textContent === name).children.find((n) => n.tagName === 'INPUT');

const openFamily = async () => {
  await click(walk(env.$app).find((n) => n.tagName === 'A' && n.textContent === 'Family'));
  await settle();
};
const unlock = async (pin) => {
  const $pin = walk(env.$app).find((n) => n.tagName === 'INPUT' && n.name === 'pin');
  $pin.value = pin;
  await submit($pin.parentNode.parentNode);
};
const openUnlockedFamily = async () => {
  await loadApp();
  await openFamily();
  await unlock('9999');
};

// holdGet stalls the next GET of path until release(), then lets it be answered
// as the server would at that moment.
const holdGet = (path) => {
  const real = globalThis.fetch;
  let release;
  const gate = new Promise((r) => { release = r; });
  let held = false;
  globalThis.fetch = async (url, init) => {
    if (!held && init.method === 'GET' && url.replace(/^\/api\/v1/, '').split('?')[0] === path) {
      held = true;
      await gate;
    }
    return real(url, init);
  };
  return { release: async () => { release(); await settle(); }, isHeld: () => held };
};
const addVacation = async () => {
  input('start_date').value = '2026-12-20';
  input('end_date').value = '2026-12-27';
  memberBox('Leo').checked = true;
  await submit(form());
};
// removeV1 confirms Remove on the card's first row (a button of the render
// that was painted before the held refresh began).
const removeV1 = async (remove) => {
  await click(remove);
  await click(remove);
};

for (const read of ['vacations', 'birthdays']) {
  const path = read === 'vacations' ? `${HP}/vacations` : `${HP}/family-members/birthdays`;
  test(`vacations 2.4: a superseded ${read} load refused with wrong_pin after a newer render painted locks the tab`, async () => {
    await openUnlockedFamily();
    const oldRemove = buttons(rows()[0], 'Remove')[0];
    const hold = holdGet(path);
    await addVacation(); // the post-Add refresh is in flight, its read held
    assert.equal(hold.isHeld(), true);
    await removeV1(oldRemove); // a newer render takes the root and paints
    assert.equal(hasVacationsCard(), true, 'the newer render painted the card');
    srv.refuse[read] = true;
    await hold.release(); // the held read comes back wrong_pin
    locked();
    assert.equal(hasVacationsCard(), false);
    assert.equal(walk(env.$app).some((n) => n.tagName === 'FORM' && n.textContent.includes('Add vacation')), false);
  });
}

test('vacations 2.4: a refusal for a PIN already replaced by a re-unlock leaves the card and the new unlock alone', async () => {
  await openUnlockedFamily();
  const hold = holdGet(`${HP}/vacations`);
  await addVacation(); // the refresh, sent with PIN 9999, is held
  assert.equal(hold.isHeld(), true);
  // The PIN changes elsewhere: the next admin write is refused (wrong_pin) and
  // the tab locks.
  srv.adminPin = '1234';
  const oldRemove = buttons(rows()[0], 'Remove')[0];
  const real = globalThis.fetch;
  globalThis.fetch = async (url, init) => (init.method === 'DELETE' ? { ok: false, status: 403, json: async () => err(403, 'wrong_pin', 'Wrong PIN.')[1] } : real(url, init));
  await removeV1(oldRemove);
  globalThis.fetch = real;
  locked();
  await unlock('1234'); // the admin unlocks with the new PIN
  assert.equal(hasVacationsCard(), true);
  srv.refuse.vacations = true; // the held read, sent with the old PIN, is refused
  await hold.release();
  assert.equal(hasVacationsCard(), true, 'the card stays');
  assert.doesNotMatch(text(), /Enter the admin PIN to manage the family\./);
  // The new PIN is still held: the next admin request carries it.
  srv.refuse.vacations = false;
  await addVacation();
  const post = calls.filter((c) => c.method === 'POST' && c.path === `${HP}/vacations`).pop();
  assert.equal(post.headers['X-Admin-PIN'], '1234');
});
