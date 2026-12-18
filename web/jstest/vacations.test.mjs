// Unit tests for the Family tab's handling of an admin PIN refusal that answers
// late (claim 2.4): a superseded read or write still locks the tab when the
// refusal invalidated the PIN the tab holds, and never when that PIN was
// already replaced by a newer unlock.
// Run: make test-js

import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import {
  installBrowser, loadApp, settle, walk, buttons, click, submit,
} from './harness.mjs';
import { installTypedFetch, typedRoutes } from './typed-fetch.mjs';
import { household, member, time, tokens } from './fixtures/dev-wire.mjs';
import { quest } from './quests-fixture.mjs';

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
let routes;

beforeEach((t) => {
  env = installBrowser();
  sessionStorage.setItem('chorus.refresh_token', 'rt');
  srv = {
    adminPin: '9999',
    vacations: [vacation('v1', '2026-12-01', '2026-12-02', ['m-maya'])],
    // The next answer to a vacations or birthdays read, as the server gives it.
    refuse: { vacations: false, birthdays: false },
  };
  // routes is the stub's route registry: a test adds or replaces a route
  // there, and its key is checked against API_ROUTES the moment it is added.
  routes = typedRoutes(t, {
    'POST /auth/refresh': () => [200, tokens({
      access_token: 'at', refresh_token: 'rt',
      user: { id: 'u1', email: 'p@example.com', display_name: 'Parent', email_verified: true },
    })],
    'GET /households': () => [200, { items: [household({ id: H, name: 'Home', timezone: 'UTC', role: 'admin' })] }],
    [`GET ${HP}/admin-pin`]: () => [200, { set: true }],
    [`POST ${HP}/admin-pin/verify`]: (q) => (q.body.pin === srv.adminPin ? [200, {}] : err(403, 'wrong_pin', 'Wrong PIN.')),
    [`GET ${HP}/quests`]: () => [200, { items: [], next_offset: null }],
    [`GET ${HP}/combos`]: () => [200, { items: [] }],
    'GET /quest-library': () => [200, { items: [] }],
    [`GET ${HP}/quests/pending`]: () => [200, { items: [] }],
    [`GET ${HP}/reward-redemptions/pending`]: () => [200, { items: [] }],
    [`GET ${HP}/family-members`]: () => [200, { items: MEMBERS.map(member) }],
    [`GET ${HP}/family-members/birthdays`]: () => (srv.refuse.birthdays ? err(403, 'wrong_pin', 'Wrong PIN.') : [200, { items: [] }]),
    [`GET ${HP}/vacations`]: () => (srv.refuse.vacations ? err(403, 'wrong_pin', 'Wrong PIN.') : [200, { items: srv.vacations }]),
    [`POST ${HP}/vacations`]: (q) => {
      const v = vacation('v-new', q.body.start_date, q.body.end_date, q.body.member_ids);
      srv.vacations = [...srv.vacations, v];
      return [201, v];
    },
    [`GET ${HP}/events`]: () => [200, { status: 'not_configured', items: [], members: [] }],
    [`PUT ${HP}/family-members/m-maya/birthday`]: (q) => [200, { member_id: 'm-maya', birthday: q.body.birthday, age: 5, word_age: null }],
    [`DELETE ${HP}/vacations/v1`]: () => { srv.vacations = srv.vacations.filter((v) => v.id !== 'v1'); return [204, null]; },
  });
  calls = installTypedFetch(t, routes);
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
  const remove = routes[`DELETE ${HP}/vacations/v1`];
  routes[`DELETE ${HP}/vacations/v1`] = () => err(403, 'wrong_pin', 'Wrong PIN.');
  await removeV1(oldRemove);
  routes[`DELETE ${HP}/vacations/v1`] = remove;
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

// holdRequest stalls the next request of method and path until release(reply):
// it then answers with reply (a refusal), or as the server would when reply is
// omitted. A refusal is answered by the typed stub too (its route's handler is
// swapped for the one dispatch), so its request body is still checked.
const refusal = (code) => err(403, code, 'Refused.');
const holdRequest = (method, path) => {
  const real = globalThis.fetch;
  let release;
  const gate = new Promise((r) => { release = r; });
  let held = false;
  let reply = null;
  globalThis.fetch = async (url, init) => {
    if (!held && init.method === method && url.replace(/^\/api\/v1/, '').split('?')[0] === path) {
      held = true;
      await gate;
      if (reply) {
        // The stub calls the handler synchronously, so the swap covers this
        // one dispatch only.
        const key = `${method} ${path}`;
        const handler = routes[key];
        routes[key] = () => reply;
        const answer = real(url, init);
        routes[key] = handler;
        return answer;
      }
    }
    return real(url, init);
  };
  return {
    isHeld: () => held,
    release: async (r) => { reply = r ?? null; release(); await settle(); },
  };
};
const openCalendar = async () => {
  await click(walk(env.$app).find((n) => n.tagName === 'A' && n.textContent === 'Calendar'));
  assert.match(text(), /No family calendar is connected/);
};
const maya = () => ({
  $date: walk(env.$app).find((n) => n.tagName === 'INPUT' && n.name === 'birthday'),
  $save: buttons(env.$app, 'Save birthday')[0],
});

test('vacations 2.4: a refusal answering after Calendar and Family were revisited locks the visible tab', async () => {
  await openUnlockedFamily();
  const hold = holdRequest('GET', `${HP}/vacations`);
  await addVacation(); // the post-Add refresh is in flight, its read held
  assert.equal(hold.isHeld(), true);
  await openCalendar();
  await openFamily(); // a fresh Family root for the same household, painted
  assert.equal(hasVacationsCard(), true);
  await hold.release(refusal('wrong_pin'));
  locked();
  assert.equal(hasVacationsCard(), false);
});

for (const order of ['birthday first', 'vacation first']) {
  test(`vacations 2.4: a held Add vacation refused with wrong_pin and a refused Save birthday both lock the tab (${order})`, async () => {
    await openUnlockedFamily();
    const post = holdRequest('POST', `${HP}/vacations`);
    const put = holdRequest('PUT', `${HP}/family-members/m-maya/birthday`);
    const { $date, $save } = maya();
    $date.value = '2000-01-01';
    input('start_date').value = '2026-12-20';
    input('end_date').value = '2026-12-27';
    memberBox('Leo').checked = true;
    const pending = [submit(form()), click($save)];
    await settle();
    assert.equal(post.isHeld() && put.isHeld(), true);
    const steps = [() => put.release(refusal('wrong_pin')), () => post.release(refusal('wrong_pin'))];
    for (const step of order === 'birthday first' ? steps : steps.reverse()) {
      await step();
    }
    await Promise.all(pending);
    locked();
    assert.equal(hasVacationsCard(), false);
  });
}

test('vacations 2.4: a stale Add vacation refusal after a fresh unlock leaves the unlocked card alone', async () => {
  await openUnlockedFamily();
  const post = holdRequest('POST', `${HP}/vacations`);
  const put = holdRequest('PUT', `${HP}/family-members/m-maya/birthday`);
  const { $date, $save } = maya();
  $date.value = '2000-01-01';
  input('start_date').value = '2026-12-20';
  input('end_date').value = '2026-12-27';
  memberBox('Leo').checked = true;
  const pending = [submit(form()), click($save)];
  await settle();
  await put.release(refusal('wrong_pin')); // another control locks the tab
  locked();
  await unlock('9999'); // a newer successful unlock
  assert.equal(hasVacationsCard(), true);
  await post.release(refusal('wrong_pin')); // the older request's refusal arrives
  await Promise.all(pending);
  assert.equal(hasVacationsCard(), true, 'the card stays unlocked');
  assert.doesNotMatch(text(), /Enter the admin PIN to manage the family\./);
  await addVacation();
  const sent = calls.filter((c) => c.method === 'POST' && c.path === `${HP}/vacations`).pop();
  assert.equal(sent.headers['X-Admin-PIN'], '9999', 'the new unlock is still held');
});

for (const code of ['wrong_pin', 'admin_pin_required']) {
  for (const bHasPin of [true, false]) {
    test(`vacations 2.4: ${code} for household A leaves household B's unlock and PIN state alone (B ${bHasPin ? 'has' : 'has no'} PIN, same digits)`, async () => {
      const HB = 'h2';
      const BP = `/households/${HB}`;
      const real = routes['GET /households'];
      routes['GET /households'] = () => [200, { items: [...real()[1].items, household({ id: HB, name: 'Work', timezone: 'UTC', role: 'admin' })] }];
      routes[`GET ${BP}/admin-pin`] = () => [200, { set: bHasPin }];
      routes[`POST ${BP}/admin-pin/verify`] = (q) => (q.body.pin === '9999' ? [200, {}] : err(403, 'wrong_pin', 'Wrong PIN.'));
      routes[`GET ${BP}/family-members`] = () => [200, { items: [member({ id: 'm-bo', household_id: HB, name: 'Bo', has_pin: false, points: 0 })] }];
      routes[`GET ${BP}/family-members/birthdays`] = () => [200, { items: [] }];
      routes[`GET ${BP}/vacations`] = () => [200, { items: [] }];
      routes[`POST ${BP}/vacations`] = (q) => [201, vacation('vb', q.body.start_date, q.body.end_date, q.body.member_ids)];
      await openUnlockedFamily();
      const hold = holdRequest('GET', `${HP}/vacations`);
      await addVacation(); // household A's refresh, sent with its PIN, is held
      assert.equal(hold.isHeld(), true);
      await click(walk(env.$app).find((n) => n.tagName === 'A' && n.textContent.startsWith('Work')));
      if (bHasPin) {
        locked();
        await unlock('9999'); // the same digits
      }
      assert.equal(hasVacationsCard(), true);
      await hold.release(refusal(code));
      assert.equal(hasVacationsCard(), true, "B's card stays");
      assert.doesNotMatch(text(), /Enter the admin PIN to manage the family\./);
      assert.match(text(), bHasPin ? /Admin PIN set/ : /No admin PIN/, "B's PIN-configured state is untouched");
      // B's next admin write still carries its unlock.
      input('start_date').value = '2026-12-20';
      input('end_date').value = '2026-12-21';
      memberBox('Bo').checked = true;
      await submit(form());
      const sent = calls.filter((c) => c.method === 'POST' && c.path === `${BP}/vacations`).pop();
      assert.equal(sent.headers['X-Admin-PIN'], bHasPin ? '9999' : undefined);
    });
  }
}

// A member write that was already in flight when a vacations refusal locked the
// tab must not bring the member view back over the unlock form: locking
// invalidates the member-view identity as well as the render generation.
const memberWrites = {
  'schedule add': {
    method: 'POST',
    path: `${HP}/quest-schedules`,
    start: async () => {
      const $form = walk(env.$app).find((n) => n.tagName === 'FORM' && walk(n).some((c) => c.name === 'quest_id'));
      walk($form).find((n) => n.name === 'date').value = '2026-12-30';
      return submit($form);
    },
  },
  'schedule removal': {
    method: 'DELETE',
    path: `${HP}/quest-schedules/s1`,
    start: async () => {
      const remove = buttons(env.$app, 'Remove')[0];
      await click(remove); // arms the 'Sure?' confirmation
      return click(remove);
    },
  },
  'points adjustment': {
    method: 'POST',
    path: `${HP}/family-members/m-maya/points-adjustments`,
    start: async () => {
      const $form = walk(env.$app).find((n) => n.tagName === 'FORM' && n.textContent.includes('Adjust points'));
      walk($form).find((n) => n.name === 'points').value = '5';
      return submit($form);
    },
  },
};
for (const [name, write] of Object.entries(memberWrites)) {
  test(`vacations 2.4: a member ${name} succeeding after a vacations refusal locked the tab leaves the unlock form`, async () => {
    await openUnlockedFamily();
    const schedule = { id: 's1', quest_id: 'q1', quest_name: 'Dishes', member_id: 'm-maya', member_name: 'Maya', start_date: '2026-12-01', repeat: false, created_at: time };
    routes[`GET ${HP}/quests`] = () => [200, { items: [quest({ name: 'Dishes' })], next_offset: null }];
    routes[`GET ${HP}/quest-schedules`] = () => [200, { items: [schedule] }];
    for (const leaf of ['points-history', 'reward-history', 'upcoming-quests']) {
      routes[`GET ${HP}/family-members/m-maya/${leaf}`] = () => [200, { items: [] }];
    }
    routes[`POST ${HP}/quest-schedules`] = ({ body }) => [201, { ...schedule, id: 's-new', start_date: body.date, repeat: body.repeat }];
    routes[`DELETE ${HP}/quest-schedules/s1`] = () => [204, null];
    routes[`POST ${HP}/family-members/m-maya/points-adjustments`] = () => [200, member({ ...MEMBERS[0], points: 5 })];

    const get = holdRequest('GET', `${HP}/vacations`);
    await addVacation(); // the post-Add vacations read is in flight, held
    assert.equal(get.isHeld(), true);
    await click(buttons(env.$app, 'History')[0]); // Maya's view takes the root
    assert.match(text(), /Maya \u2014 0 points/);
    const held = holdRequest(write.method, write.path);
    const pending = write.start(); // the member write is in flight, held
    await settle();
    await settle();
    assert.equal(held.isHeld(), true);
    await get.release(refusal('wrong_pin')); // the vacations read locks the tab
    locked();
    await held.release(); // the member write now succeeds
    await pending;
    locked();
    assert.doesNotMatch(text(), /Maya \u2014/, 'the member view did not come back');
    assert.equal(hasVacationsCard(), false);
  });
}
