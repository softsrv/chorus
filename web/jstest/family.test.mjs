// Unit tests for the Family tab's admin points history and admin points
// adjustments (task 1 CLM-1..3, CLM-5; task 2 CLM-4..6, CLM-8).
// Run: make test-js
//
// app.js and api.js run as shipped against a minimal DOM; only the server
// (fetch) is a stub, answering from the canned fixtures in ./fixtures.

import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import {
  installBrowser, installFetch, loadApp, settle, walk, buttons, click, submit, sectionNode, captureConsoleErrors,
} from './harness.mjs';
import * as withHistory from './fixtures/family-member-history.fixture.mjs';
import * as noHistory from './fixtures/family-member-no-history.fixture.mjs';
import * as adminAdjustment from './fixtures/family-member-admin-adjustment.fixture.mjs';
import * as overRemoval from './fixtures/family-member-over-removal.fixture.mjs';

import { LIMITS } from '../static/js/contract.gen.js';

const H = 'h1';
const HP = `/households/${H}`;

let env;
let srv;
let calls;

const err = (status, code, message = code) => [status, { error: { code, message } }];

function routes() {
  const r = {
    'POST /auth/refresh': () => [200, {
      access_token: 'at', refresh_token: 'rt',
      user: { id: 'u1', email: 'p@example.com', display_name: 'Parent', email_verified: true },
    }],
    'GET /households': () => [200, { items: [{ id: H, name: 'Home', timezone: 'UTC', role: 'admin' }] }],
    [`GET ${HP}/admin-pin`]: () => [200, { set: srv.adminPinSet }],
    [`POST ${HP}/admin-pin/verify`]: (q) => (q.body.pin === srv.adminPin ? [204, null] : err(403, 'wrong_pin', 'Wrong PIN.')),
    [`GET ${HP}/quests`]: () => [200, { items: srv.quests, next_offset: null }],
    [`GET ${HP}/combos`]: () => [200, { items: [] }],
    'GET /quest-library': () => [200, { items: [] }],
    [`GET ${HP}/quests/pending`]: () => [200, { items: [] }],
    [`GET ${HP}/reward-redemptions/pending`]: () => [200, { items: [] }],
    [`GET ${HP}/family-members`]: () => [200, { items: srv.members }],
    [`GET ${HP}/family-members/birthdays`]: () => srv.birthdays(),
    [`GET ${HP}/quest-schedules`]: (q) => srv.listSchedules(q),
    [`POST ${HP}/quest-schedules`]: (q) => srv.createSchedule(q),
    [`GET ${HP}/vacations`]: (q) => srv.listVacations(q),
    [`POST ${HP}/vacations`]: (q) => srv.createVacation(q),
  };
  for (const s of srv.schedules) {
    r[`DELETE ${HP}/quest-schedules/${s.id}`] = (q) => srv.deleteSchedule(q, s);
  }
  for (const v of srv.vacations) {
    r[`DELETE ${HP}/vacations/${v.id}`] = (q) => srv.deleteVacation(q, v);
  }
  for (const m of srv.members) {
    r[`GET ${HP}/family-members/${m.id}/points-history`] = (q) => srv.history(q, m);
    r[`GET ${HP}/family-members/${m.id}/reward-history`] = (q) => srv.rewardHistory(q, m);
    r[`GET ${HP}/family-members/${m.id}/upcoming-quests`] = (q) => srv.upcoming(q, m);
    r[`POST ${HP}/family-members/${m.id}/points-adjustments`] = (q) => srv.adjust(q, m);
    r[`POST ${HP}/family-members/${m.id}/verify`] = (q) => ((q.body.pin || '') === '' && !m.has_pin ? [204, null] : err(403, 'wrong_pin'));
  }
  return r;
}

beforeEach(() => {
  env = installBrowser();
  sessionStorage.setItem('chorus.refresh_token', 'rt');
  srv = {
    adminPinSet: false,
    adminPin: '9999',
    members: withHistory.members,
    birthdays: () => [200, { items: [] }],
    history: (_, m) => [200, { items: srv.fixture.pointsHistory[m.id] }],
    rewardHistory: () => [200, { items: [] }],
    adjust: () => err(500, 'unexpected', 'no adjust stub'),
    fixture: withHistory,
    // Scheduled quests: the household's quests for the Quest select, and the
    // household's schedules (every member's; the view filters to its member).
    quests: [],
    schedules: [],
    listSchedules: () => [200, { items: srv.schedules }],
    createSchedule: () => err(500, 'unexpected', 'no schedule stub'),
    deleteSchedule: (_, s) => { srv.schedules = srv.schedules.filter((x) => x !== s); return [204, null]; },
    // The viewed member's upcoming scheduled quests (soonest first).
    upcoming: () => [200, { items: [] }],
    // The household's vacations (admin-PIN gated), as the API lists them.
    vacations: [],
    listVacations: () => [200, { items: srv.vacations }],
    createVacation: () => err(500, 'unexpected', 'no vacation stub'),
    deleteVacation: (_, v) => { srv.vacations = srv.vacations.filter((x) => x !== v); return [204, null]; },
  };
  calls = installFetch(new Proxy({}, { get: (_, k) => routes()[k] }));
});

const use = (fixture) => { srv.fixture = fixture; srv.members = fixture.members; };
const text = () => env.$app.textContent;
const openFamily = async () => {
  await click(walk(env.$app).find((n) => n.tagName === 'A' && n.textContent === 'Family'));
  await settle();
};
const unlock = async (pin) => {
  const $pin = walk(env.$app).find((n) => n.tagName === 'INPUT' && n.name === 'pin');
  $pin.value = pin;
  await submit($pin.parentNode.parentNode);
};
test('dev PIN forms use the generated digit count and keep member creation optional', async () => {
  const path = `${HP}/family-members/${srv.members[0].id}/pin`;
  calls = installFetch({
    ...routes(),
    [`PUT ${path}`]: () => [204, null],
    [`POST ${HP}/family-members`]: ({ body }) => [201, { ...body, id: 'm-new', has_pin: false, points: 0 }],
  });
  await loadApp();
  await openFamily();
  const digits = LIMITS.PIN_DIGITS;
  const exact = '7'.repeat(digits);
  const setter = buttons(env.$app, 'Change PIN')[0];
  assert.ok(setter);
  await click(setter);
  const pinFields = () => walk(env.$app).filter((n) => n.tagName === 'INPUT' && n.name === 'pin');
  const required = pinFields().find((n) => n.getAttribute('placeholder') === `${digits} digits`);
  assert.ok(required?.required);
  const optional = pinFields().find((n) => n.parentNode.textContent.includes(`PIN (optional, ${digits} digits)`));
  assert.ok(optional && !optional.required);
  const memberWrites = () => calls.filter((c) => c.method === 'PUT' && c.path.endsWith('/pin'));
  for (const invalid of [exact.slice(1), `${exact}7`, '７'.repeat(digits)]) {
    required.value = invalid;
    await submit(required.parentNode.parentNode);
    assert.ok(required.parentNode.textContent.includes(`must be exactly ${digits} digits`));
    assert.deepEqual(memberWrites(), []);
  }
  required.value = exact;
  await submit(required.parentNode.parentNode);
  await settle();
  assert.deepEqual(memberWrites().map((c) => c.body), [{ pin: exact }]);
  const blank = pinFields().find((n) => n.parentNode.textContent.includes(`PIN (optional, ${digits} digits)`));
  const addForm = blank.parentNode.parentNode;
  walk(addForm).find((n) => n.name === 'name').value = 'New kid';
  const adds = () => calls.filter((c) => c.method === 'POST' && c.path === `${HP}/family-members`).map((c) => c.body);
  blank.value = '７'.repeat(digits);
  await submit(addForm);
  assert.ok(blank.parentNode.textContent.includes(`must be exactly ${digits} digits`));
  assert.deepEqual(adds(), []);
  blank.value = '';
  await submit(addForm);
  assert.deepEqual(adds(), [{ name: 'New kid' }]);
});

const historyCalls = (id) => calls.filter((c) => c.method === 'GET' && c.path === `${HP}/family-members/${id}/points-history`);
const h3s = () => walk(env.$app).filter((n) => n.tagName === 'H3' && !['New household', 'Admin PIN', 'Vacations'].includes(n.textContent)).map((n) => n.textContent);

test('admin points history CLM-1: History opens the member view with heading, Back, and the history table in API order', async () => {
  await loadApp();
  await openFamily();
  assert.equal(buttons(env.$app, 'History').length, 1, 'one History control per member row');
  assert.deepEqual(historyCalls('m-maya'), [], 'detail reads do not start on the list');
  const before = calls.length;
  await click(buttons(env.$app, 'History')[0]);
  assert.deepEqual(calls.slice(before), [
    '/family-members/m-maya/points-history', '/family-members/m-maya/reward-history',
    '/quests?limit=100', '/quest-schedules', '/family-members/m-maya/upcoming-quests',
  ].map((suffix) => ({
    method: 'GET', path: HP + suffix.split('?')[0], url: HP + suffix, body: undefined,
    headers: { Accept: 'application/json', Authorization: 'Bearer at' },
  })));
  assert.deepEqual(h3s(), ['Maya — 42 points']);
  assert.equal(buttons(env.$app, 'History').length, 0, 'family list replaced');
  assert.equal(buttons(env.$app, 'Rename').length, 0, 'family list replaced');
  assert.equal(buttons(env.$app, 'Add member').length, 0, 'family list replaced');
  const back = buttons(env.$app, 'Back to family');
  assert.equal(back.length, 1);

  const historyNode = sectionNode(env.$app, 'Points history');
  assert.ok(historyNode, 'Points history section exists');
  // Heading, then Back, then scheduling, then the points history, then the reward history.
  const order = walk(env.$app).filter((n) => (n.tagName === 'H3' && n.textContent.includes('points')) || n.tagName === 'H4' || n === back[0]);
  assert.deepEqual(order.map((n) => n.tagName), ['H3', 'BUTTON', 'H4', 'H4', 'H4', 'H4', 'H4']);
  assert.deepEqual(order.slice(2).map((n) => n.textContent), ['Schedule a quest', 'Scheduled', 'Upcoming', 'Points history', 'Reward history']);

  const ths = walk(historyNode).filter((n) => n.tagName === 'TH').map((n) => n.textContent);
  assert.deepEqual(ths, ['Date', 'Points', 'Reason']);
  const trs = walk(historyNode).filter((n) => n.tagName === 'TBODY').flatMap((b) => walk(b).filter((n) => n.tagName === 'TR'));
  const rowData = trs.map((tr) => walk(tr).filter((n) => n.tagName === 'TD').map((td) => td.textContent));
  assert.deepEqual(rowData.map((r) => [r[1], r[2]]), [['+5', 'Quest: Feed the cat'], ['+3', 'Combo bonus']]);
  for (const tr of trs) {
    for (const td of walk(tr).filter((n) => n.tagName === 'TD')) assert.equal(td.children.length, 0, 'cells hold text only');
  }

  await click(back[0]);
  assert.deepEqual(h3s(), ['Family']);
  assert.match(text(), /Maya42 points/);
  assert.equal(buttons(env.$app, 'History').length, 1, 'member list is back');
  assert.equal(sectionNode(env.$app, 'Points history'), null);
});

test('admin points history CLM-1: a history answer that arrives after Back is not rendered over the family list', async () => {
  await loadApp();
  await openFamily();
  const realFetch = globalThis.fetch;
  let release;
  globalThis.fetch = async (url, init) => {
    if (url.endsWith('/points-history')) await new Promise((r) => { release = r; });
    return realFetch(url, init);
  };
  const opening = click(buttons(env.$app, 'History')[0]);
  await settle();
  assert.match(sectionNode(env.$app, 'Points history').textContent, /Loading points history/);
  await click(buttons(env.$app, 'Back to family')[0]);
  release();
  await opening;
  await settle();
  globalThis.fetch = realFetch;
  assert.deepEqual(h3s(), ['Family']);
  assert.equal(sectionNode(env.$app, 'Points history'), null, 'stale history not rendered');
});

test('admin points history CLM-1: a failing history read shows an inline error inside the member view', async () => {
  srv.history = () => err(429, 'rate_limited', 'Too many requests.');
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  assert.deepEqual(h3s(), ['Maya — 42 points']);
  assert.match(sectionNode(env.$app, 'Points history').textContent, /Could not load points history/);
  assert.equal(buttons(env.$app, 'Back to family').length, 1);
});

test('admin points history CLM-2: an empty history shows the empty text and no table', async () => {
  use(noHistory);
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  assert.deepEqual(h3s(), ['Leo — 0 points']);
  const historyNode = sectionNode(env.$app, 'Points history');
  assert.ok(historyNode);
  const ps = walk(historyNode).filter((n) => n.tagName === 'P').map((n) => n.textContent);
  assert.deepEqual(ps, ['No points history yet.']);
  assert.equal(walk(env.$app).filter((n) => n.tagName === 'TABLE').length, 0, 'no table');
});

test('admin points history CLM-3: with no admin PIN set, the history read sends no PIN header', async () => {
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  const [call] = historyCalls('m-maya');
  assert.ok(call, 'points-history was read');
  assert.equal(call.headers['X-Admin-PIN'], undefined);
  assert.equal(call.headers['X-Member-PIN'], undefined);
});

test('admin points history CLM-3: with an admin PIN set, the locked tab has no History control; unlocked, the read sends X-Admin-PIN', async () => {
  srv.adminPinSet = true;
  srv.history = (q, m) => (q.headers['X-Admin-PIN'] === '9999' ? [200, { items: withHistory.pointsHistory[m.id] }] : err(403, 'wrong_pin'));
  await loadApp();
  await openFamily();
  assert.match(text(), /Enter the admin PIN to manage the family\./);
  assert.equal(buttons(env.$app, 'History').length, 0, 'locked tab renders no History control');
  assert.equal(historyCalls('m-maya').length, 0);

  await unlock('9999');
  await click(buttons(env.$app, 'History')[0]);
  const [call] = historyCalls('m-maya');
  assert.equal(call.headers['X-Admin-PIN'], '9999');
  assert.equal(call.headers['X-Member-PIN'], undefined);
  assert.deepEqual(h3s(), ['Maya — 42 points']);
  assert.equal(walk(sectionNode(env.$app, 'Points history')).filter((n) => n.tagName === 'TR').length, 3, 'header row + 2 entries');
});

test('admin points history CLM-3: a wrong_pin on the history read locks the tab again', async () => {
  srv.adminPinSet = true;
  await loadApp();
  await openFamily();
  await unlock('9999');
  srv.history = () => err(403, 'wrong_pin', 'Wrong PIN.');
  await click(buttons(env.$app, 'History')[0]);
  assert.match(text(), /Enter the admin PIN to manage the family\./);
  assert.equal(buttons(env.$app, 'History').length, 0);
});

test('admin points history CLM-5: with no members, the empty text shows with the Add member form and no History or points controls', async () => {
  srv.members = [];
  await loadApp();
  await openFamily();
  assert.match(text(), /No family members yet\. Add one to get started\./);
  assert.equal(buttons(env.$app, 'Add member').length, 1);
  assert.equal(buttons(env.$app, 'History').length, 0);
  assert.equal(sectionNode(env.$app, 'Points history'), null);
  assert.equal(walk(env.$app).filter((n) => n.tagName === 'INPUT' && n.name === 'points').length, 0, 'no points form');
});

// ── Reward history in the member view ───────────────────────────────────────

const rewardHistoryCalls = (id) => calls.filter((c) => c.method === 'GET' && c.path === `${HP}/family-members/${id}/reward-history`);
const movieNight = { id: 'rr1', member_id: 'm-maya', reward_id: 'r-movie', description: 'Movie night', cost: 100, status: 'approved', requested_at: '2025-11-17T12:00:00Z', decided_at: '2025-11-18T12:00:00Z' };

test('reward history CLM-8/CLM-9: History reads reward-history with X-Admin-PIN and shows Date/Reward/Points beside the points history', async () => {
  srv.adminPinSet = true;
  srv.rewardHistory = (q) => (q.headers['X-Admin-PIN'] === '9999' ? [200, { items: [movieNight] }] : err(403, 'wrong_pin'));
  await loadApp();
  await openFamily();
  await unlock('9999');
  await click(buttons(env.$app, 'History')[0]);
  const reads = rewardHistoryCalls('m-maya');
  assert.equal(reads.length, 1, 'reward-history read once');
  assert.equal(reads[0].headers['X-Admin-PIN'], '9999');
  assert.equal(reads[0].headers['X-Member-PIN'], undefined);

  assert.ok(sectionNode(env.$app, 'Points history'), 'points history still shown');
  const node = sectionNode(env.$app, 'Reward history');
  assert.ok(node, 'Reward history section exists');
  assert.deepEqual(walk(node).filter((n) => n.tagName === 'TH').map((n) => n.textContent), ['Date', 'Reward', 'Points']);
  const tds = walk(node).filter((n) => n.tagName === 'TD');
  assert.deepEqual(tds.slice(1).map((td) => td.textContent), ['Movie night', '100']);
  assert.ok(tds[0].textContent.length > 0, 'date shown');
  for (const td of tds) assert.equal(td.children.length, 0, 'cells hold text only');
});

test('reward history CLM-10: no redeemed rewards shows the empty text and no table in the section', async () => {
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  const node = sectionNode(env.$app, 'Reward history');
  assert.deepEqual(walk(node).filter((n) => n.tagName === 'P').map((n) => n.textContent), ['No rewards redeemed yet']);
  assert.equal(walk(node).filter((n) => n.tagName === 'TABLE').length, 0, 'no table');
});

test('reward history CLM-8: an answer that arrives after Back is not rendered over the family list', async () => {
  srv.rewardHistory = () => [200, { items: [movieNight] }];
  await loadApp();
  await openFamily();
  const realFetch = globalThis.fetch;
  let release;
  globalThis.fetch = async (url, init) => {
    if (url.endsWith('/reward-history')) await new Promise((r) => { release = r; });
    return realFetch(url, init);
  };
  const opening = click(buttons(env.$app, 'History')[0]);
  await settle();
  assert.match(sectionNode(env.$app, 'Reward history').textContent, /Loading reward history/);
  await click(buttons(env.$app, 'Back to family')[0]);
  release();
  await opening;
  await settle();
  globalThis.fetch = realFetch;
  assert.deepEqual(h3s(), ['Family']);
  assert.equal(sectionNode(env.$app, 'Reward history'), null, 'stale reward history not rendered');
  assert.doesNotMatch(text(), /Movie night/);
});

test('reward history CLM-8: a wrong_pin on the reward-history read locks the tab again', async () => {
  srv.adminPinSet = true;
  await loadApp();
  await openFamily();
  await unlock('9999');
  srv.rewardHistory = () => err(403, 'wrong_pin', 'Wrong PIN.');
  await click(buttons(env.$app, 'History')[0]);
  assert.match(text(), /Enter the admin PIN to manage the family\./);
  assert.equal(buttons(env.$app, 'History').length, 0);
  assert.equal(sectionNode(env.$app, 'Reward history'), null);
});

test('reward history CLM-8: a failing reward-history read shows an inline error and keeps the points history', async () => {
  srv.rewardHistory = () => err(429, 'rate_limited', 'Too many requests.');
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  assert.deepEqual(h3s(), ['Maya — 42 points']);
  assert.match(sectionNode(env.$app, 'Reward history').textContent, /Could not load reward history/);
  assert.equal(walk(sectionNode(env.$app, 'Points history')).filter((n) => n.tagName === 'TABLE').length, 1);
});

// ── Admin points adjustments ────────────────────────────────────────────────

const adjustForm = () => walk(env.$app).find((n) => n.tagName === 'FORM'
  && walk(n).some((c) => c.tagName === 'LEGEND' && c.textContent === 'Adjust points'));
const field = (name, value) => walk(adjustForm()).find((n) => n.tagName === 'INPUT' && n.name === name && (value === undefined || n.value === value));
const fill = ({ points, dir = 'add', reason = '' }) => {
  field('points').value = String(points);
  // The harness DOM does not toggle radio groups on click: set them as a browser would.
  field('direction', 'add').checked = dir === 'add';
  field('direction', 'remove').checked = dir === 'remove';
  field('reason').value = reason;
};
const historyRows = () => {
  const node = sectionNode(env.$app, 'Points history');
  return walk(node).filter((n) => n.tagName === 'TBODY').flatMap((b) => walk(b).filter((n) => n.tagName === 'TR'))
    .map((tr) => walk(tr).filter((n) => n.tagName === 'TD').map((td) => td.textContent));
};
const adjustCalls = (id) => calls.filter((c) => c.method === 'POST' && c.path === `${HP}/family-members/${id}/points-adjustments`);

// A stateful stand-in for the adjust endpoint: it applies the signed amount to
// the member and puts an admin row on top of the history, as the server does.
const applyingServer = (fixture) => {
  const members = fixture.members.map((m) => ({ ...m }));
  const history = Object.fromEntries(Object.entries(fixture.pointsHistory).map(([k, v]) => [k, [...v]]));
  srv.members = members;
  srv.fixture = { members, pointsHistory: history };
  srv.adjust = (q, m) => {
    const live = members.find((x) => x.id === m.id);
    live.points += q.body.points;
    history[m.id].unshift({
      id: `pa-new-${history[m.id].length}`, kind: 'admin', points: q.body.points,
      reason: q.body.reason || 'Adjusted by admin', earned_at: '2025-02-01T12:00:00Z', created_at: '2025-02-01T12:00:00Z',
    });
    return [200, { ...live }];
  };
};

test('admin points CLM-4: the member view has the heading, Back above the adjust form, and Points history; Back returns to the list', async () => {
  use(adminAdjustment);
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  assert.deepEqual(h3s(), ['Maya — 42 points']);
  const back = buttons(env.$app, 'Back to family')[0];
  const order = walk(env.$app).filter((n) => n === back || n.tagName === 'LEGEND' || n.tagName === 'H4');
  assert.deepEqual(order.map((n) => n.textContent), ['Back to family', 'Adjust points', 'Schedule a quest', 'Scheduled', 'Upcoming', 'Points history', 'Reward history']);
  await click(back);
  assert.deepEqual(h3s(), ['Family']);
  assert.equal(adjustForm(), undefined, 'no adjust form on the family list');
});

test('admin points CLM-6: history rows keep API order with signed amounts; only admin rows carry (admin adjustment)', async () => {
  use(adminAdjustment);
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  assert.deepEqual(historyRows().map((r) => [r[1], r[2]]), [
    ['+10', 'helped grandma (admin adjustment)'],
    ['-5', 'left toys out (admin adjustment)'],
    ['+5', 'Quest: Feed the cat'],
    ['+3', 'Combo bonus'],
  ]);
  assert.ok(!sectionNode(env.$app, 'Points history').textContent.includes('(from admin)'), 'admin view uses its own label');
});

test('admin points CLM-5: the adjust form has Points, Add (default) / Remove, an optional Reason (max 200) and Save', async () => {
  use(adminAdjustment);
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  const $form = adjustForm();
  assert.ok($form, 'Adjust points fieldset');
  assert.equal(walk($form).filter((n) => n.tagName === 'FIELDSET').length, 1);
  assert.equal(field('points').type, 'number');
  assert.equal(field('direction', 'add').checked, true, 'Add is the default');
  assert.equal(field('direction', 'remove').checked, false);
  assert.equal(field('reason').getAttribute('maxlength'), '200');
  assert.equal(field('reason').required, false, 'reason is optional');
  const labels = walk($form).filter((n) => n.tagName === 'SPAN').map((n) => n.textContent);
  assert.deepEqual(labels, ['Points', 'Add', 'Remove', 'Reason']);
  assert.equal(buttons($form, 'Save').length, 1);
  assert.equal(buttons($form, 'Save')[0].className, 'btn btn-primary btn-sm');
});

test('admin points CLM-5/CLM-4/CLM-6: Add 10 POSTs +10 with the reason and X-Admin-PIN, then the heading and history show the change', async () => {
  srv.adminPinSet = true;
  applyingServer(withHistory);
  await loadApp();
  await openFamily();
  await unlock('9999');
  await click(buttons(env.$app, 'History')[0]);
  fill({ points: 10, dir: 'add', reason: 'helped grandma' });
  await submit(adjustForm());
  const [call] = adjustCalls('m-maya');
  assert.deepEqual(call.body, { points: 10, reason: 'helped grandma' });
  assert.equal(call.headers['X-Admin-PIN'], '9999');
  assert.deepEqual(h3s(), ['Maya — 52 points'], 'heading total refreshed');
  assert.deepEqual(historyRows()[0].slice(1), ['+10', 'helped grandma (admin adjustment)'], 'new entry on top');
});

test('admin points CLM-5: Remove 5 POSTs -5 and the history shows -5; a blank reason is sent as blank', async () => {
  applyingServer(withHistory);
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  fill({ points: 5, dir: 'remove' });
  await submit(adjustForm());
  const [call] = adjustCalls('m-maya');
  assert.deepEqual(call.body, { points: -5, reason: '' });
  assert.equal(call.headers['X-Admin-PIN'], undefined, 'no admin PIN set, none sent');
  assert.deepEqual(h3s(), ['Maya — 37 points']);
  assert.deepEqual(historyRows()[0].slice(1), ['-5', 'Adjusted by admin (admin adjustment)']);
});

test('admin points CLM-5: a zero or non-whole amount is refused on the form and nothing is sent', async () => {
  use(adminAdjustment);
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  for (const points of ['0', '2.5', '']) {
    fill({ points });
    await submit(adjustForm());
    const alert = walk(adjustForm()).find((n) => n.getAttribute('role') === 'alert');
    assert.ok(alert, `alert for ${JSON.stringify(points)}`);
  }
  assert.equal(adjustCalls('m-maya').length, 0);
});

test('admin points CLM-8: a 422 on points shows inline between Remove and Reason, keeps the values, and changes nothing', async () => {
  use(overRemoval);
  srv.adjust = () => [422, overRemoval.overRemovalError];
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  const before = historyRows();
  fill({ points: 5, dir: 'remove' });
  await submit(adjustForm());
  assert.equal(adjustCalls('m-leo').length, 1);
  const $form = adjustForm();
  const alert = walk($form).find((n) => n.getAttribute('role') === 'alert');
  assert.ok(alert, 'inline alert');
  assert.equal(alert.textContent, "Leo only has 3 points — you can't remove 5.");
  const fieldset = walk($form).find((n) => n.tagName === 'FIELDSET');
  assert.ok(walk(fieldset).includes(alert), 'alert is inside the fieldset');
  const order = walk(fieldset).filter((n) => n === alert || n === field('direction', 'remove') || n === field('reason'));
  assert.deepEqual(order, [field('direction', 'remove'), alert, field('reason')]);
  assert.equal(field('points').value, '5', 'entered amount kept');
  assert.equal(field('direction', 'remove').checked, true, 'direction kept');
  assert.deepEqual(h3s(), ['Leo — 3 points']);
  assert.deepEqual(historyRows(), before);
});

test('admin points CLM-8: a 422 on reason shows its error inline the same way', async () => {
  use(adminAdjustment);
  srv.adjust = () => [422, { error: { code: 'validation_error', message: 'Check the highlighted field.', fields: { reason: 'must be at most 200 characters' } } }];
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  fill({ points: 1, reason: 'x' });
  await submit(adjustForm());
  const alert = walk(adjustForm()).find((n) => n.getAttribute('role') === 'alert');
  assert.equal(alert.textContent, 'must be at most 200 characters');
  assert.equal(field('reason').value, 'x');
  assert.deepEqual(h3s(), ['Maya — 42 points']);
});

test('admin points: a wrong_pin on save locks the tab again', async () => {
  srv.adminPinSet = true;
  use(adminAdjustment);
  srv.adjust = () => err(403, 'wrong_pin', 'Wrong PIN.');
  await loadApp();
  await openFamily();
  await unlock('9999');
  await click(buttons(env.$app, 'History')[0]);
  fill({ points: 1 });
  await submit(adjustForm());
  assert.match(text(), /Enter the admin PIN to manage the family\./);
});

test('admin points 2.1/7: after an adjustment to the active member, their quest card history, header and picker show the new total', async () => {
  applyingServer(noHistory);
  await loadApp();
  const startingWith = (prefix) => walk(env.$app).find((n) => n.tagName === 'BUTTON' && n.textContent.startsWith(prefix));
  await click(buttons(env.$app, 'Switch member')[0]);
  await click(startingWith('Leo'));
  await settle();
  assert.match(text(), /Viewing as: Leo · 0 points/);
  assert.match(sectionNode(env.$app, 'Points history').textContent, /No points yet/);
  assert.equal(historyCalls('m-leo').length, 1, 'the card read the history once');

  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  fill({ points: 7, dir: 'add', reason: 'helped grandma' });
  await submit(adjustForm());
  await settle();
  assert.deepEqual(h3s(), ['Leo — 7 points']);
  assert.match(text(), /Viewing as: Leo · 7 points/, 'member bar total re-read after the save');

  await click(walk(env.$app).find((n) => n.tagName === 'A' && n.textContent === 'Quests'));
  await settle();
  assert.deepEqual(historyRows().map((r) => [r[1], r[2]]), [['+7', 'helped grandma (from admin)']]);
  assert.match(text(), /Viewing as: Leo · 7 points/);
  await click(buttons(env.$app, 'Switch member')[0]);
  assert.ok(startingWith('Leo · 7 points'), 'picker shows the new total');
});

// ── Scheduled quests (CLM-7) ─────────────────────────────────────────────────

const QUESTS = [{ id: 'q-cat', name: 'Feed the cat' }, { id: 'q-room', name: 'Clean your room' }];
const schedule = (id, questId, questName, memberId, date) => ({
  id, household_id: H, quest_id: questId, quest_name: questName, member_id: memberId, member_name: 'x', start_date: date,
});
const scheduleForm = () => sectionNode(env.$app, 'Schedule a quest').children.find((n) => n.tagName === 'FORM');
const scheduledText = () => sectionNode(env.$app, 'Scheduled').textContent;
const openMayaWithPin = async () => {
  srv.adminPinSet = true;
  await loadApp();
  await openFamily();
  await unlock('9999');
  await click(buttons(env.$app, 'History')[0]);
};

test('scheduled quests CLM-7: Schedule POSTs {quest_id, member_id, date, repeat} with X-Admin-PIN and the view shows the new schedule', async () => {
  srv.quests = QUESTS;
  srv.createSchedule = (q) => {
    const s = schedule('s-new', q.body.quest_id, 'Clean your room', q.body.member_id, q.body.date);
    srv.schedules = [...srv.schedules, s];
    return [201, s];
  };
  await openMayaWithPin();
  const form = scheduleForm();
  const $select = walk(form).find((n) => n.tagName === 'SELECT');
  assert.deepEqual(walk($select).filter((n) => n.tagName === 'OPTION').map((o) => o.textContent), ['Feed the cat', 'Clean your room']);
  $select.value = 'q-room';
  walk(form).find((n) => n.tagName === 'INPUT' && n.type === 'date').value = '2026-11-21';
  assert.equal(buttons(form, 'Schedule').length, 1);
  assert.equal(buttons(form, 'Schedule')[0].className, 'btn btn-primary btn-sm');
  await submit(form);
  const post = calls.find((c) => c.method === 'POST' && c.path === `${HP}/quest-schedules`);
  assert.deepEqual(post.body, { quest_id: 'q-room', member_id: 'm-maya', date: '2026-11-21', repeat: false });
  assert.equal(post.headers['X-Admin-PIN'], '9999');
  assert.match(scheduledText(), /Clean your room — from 2026-11-21/);
});

test('repeat CLM-10: ticking Repeat sends repeat true and a repeated schedule reads "from <date>, repeats"', async () => {
  srv.quests = QUESTS;
  srv.schedules = [{ ...schedule('s-one', 'q-room', 'Clean your room', 'm-maya', '2026-11-25'), repeat: false }];
  srv.createSchedule = (q) => {
    const s = { ...schedule('s-rep', q.body.quest_id, 'Feed the cat', q.body.member_id, q.body.date), repeat: q.body.repeat };
    srv.schedules = [s, ...srv.schedules];
    return [201, s];
  };
  await openMayaWithPin();
  const form = scheduleForm();
  walk(form).find((n) => n.tagName === 'INPUT' && n.type === 'date').value = '2026-11-21';
  const $repeat = walk(form).find((n) => n.tagName === 'INPUT' && n.type === 'checkbox');
  assert.ok($repeat, 'the form has a Repeat checkbox');
  assert.match(form.textContent, /Repeat \(every time the quest's cooldown ends\)/);
  await click($repeat);
  assert.equal($repeat.checked, true);
  await submit(form);
  const post = calls.find((c) => c.method === 'POST' && c.path === `${HP}/quest-schedules`);
  assert.deepEqual(post.body, { quest_id: 'q-cat', member_id: 'm-maya', date: '2026-11-21', repeat: true });
  assert.match(scheduledText(), /Feed the cat — from 2026-11-21, repeats/);
  assert.match(scheduledText(), /Clean your room — from 2026-11-25(?!, repeats)/);
});

test('scheduled quests CLM-7: a refused date shows the server message on the form and keeps the view', async () => {
  srv.quests = QUESTS;
  srv.createSchedule = () => [422, { error: { code: 'validation_failed', message: 'One or more fields are invalid.', fields: { date: 'Date must be today or later.' } } }];
  await openMayaWithPin();
  await submit(scheduleForm());
  const alert = walk(scheduleForm()).find((n) => n.getAttribute('role') === 'alert');
  assert.equal(alert.textContent, 'Date must be today or later.');
  assert.deepEqual(h3s(), ['Maya — 42 points']);
});

test('scheduled quests CLM-7: the list shows only this member\'s schedules; Remove confirms, sends DELETE and the empty line follows', async () => {
  srv.schedules = [
    schedule('s1', 'q-cat', 'Feed the cat', 'm-maya', '2026-11-22'),
    schedule('s2', 'q-room', 'Clean your room', 'm-other', '2026-11-23'),
  ];
  await openMayaWithPin();
  assert.match(scheduledText(), /Feed the cat — from 2026-11-22/);
  assert.doesNotMatch(scheduledText(), /Clean your room/, 'another member\'s schedule is not listed');
  const remove = buttons(sectionNode(env.$app, 'Scheduled'), 'Remove');
  assert.equal(remove.length, 1);
  assert.equal(remove[0].className, 'btn btn-ghost btn-xs');
  await click(remove[0]);
  assert.equal(remove[0].textContent, 'Sure?');
  assert.equal(calls.filter((c) => c.method === 'DELETE').length, 0, 'first click only arms');
  await click(remove[0]);
  const del = calls.filter((c) => c.method === 'DELETE');
  assert.deepEqual(del.map((c) => c.path), [`${HP}/quest-schedules/s1`]);
  assert.equal(del[0].headers['X-Admin-PIN'], '9999');
  assert.match(scheduledText(), /No quests are scheduled\./);
});

test('scheduled quests CLM-7: with no schedules the Scheduled section says so', async () => {
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  const empty = walk(sectionNode(env.$app, 'Scheduled')).find((n) => n.tagName === 'P');
  assert.equal(empty.textContent, 'No quests are scheduled.');
  assert.equal(empty.className, 'text-xs opacity-60');
});

test('scheduled quests CLM-7: a failed schedules read shows an inline error, not an empty list', async () => {
  srv.listSchedules = () => err(500, 'internal', 'boom');
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  assert.match(text(), /Could not load scheduled quests\. Reload to try again\./);
  assert.doesNotMatch(text(), /No quests are scheduled\./);
});

test('scheduled quests CLM-7: a wrong_pin on Schedule locks the tab again', async () => {
  srv.quests = QUESTS;
  srv.createSchedule = () => err(403, 'wrong_pin', 'Wrong PIN.');
  await openMayaWithPin();
  await submit(scheduleForm());
  assert.match(text(), /Enter the admin PIN to manage the family\./);
});

test('scheduled quests CLM-7: a wrong_pin on Remove locks the tab again', async () => {
  srv.schedules = [schedule('s1', 'q-cat', 'Feed the cat', 'm-maya', '2026-11-22')];
  srv.deleteSchedule = () => err(403, 'wrong_pin', 'Wrong PIN.');
  await openMayaWithPin();
  const remove = buttons(sectionNode(env.$app, 'Scheduled'), 'Remove')[0];
  await click(remove);
  await click(remove);
  assert.match(text(), /Enter the admin PIN to manage the family\./);
});

// ── Upcoming quests in the admin member view (upcoming CLM-2, CLM-5) ──────────

const upcomingNode = () => sectionNode(env.$app, 'Upcoming');
const upcomingRows = () => walk(upcomingNode()).filter((n) => n.tagName === 'LI');

test('upcoming CLM-5: the member view lists the member\'s upcoming quests in API order with date, name and a Repeats badge', async () => {
  srv.upcoming = (_, m) => [200, {
    items: m.id === 'm-maya'
      ? [
        { schedule_id: 's1', quest_id: 'q-cat', quest_name: 'Feed the cat', next_date: '2026-11-22', repeat: true },
        { schedule_id: 's2', quest_id: 'q-room', quest_name: 'Clean your room', next_date: '2026-11-24', repeat: false },
      ]
      : [],
  }];
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  const call = calls.find((c) => c.method === 'GET' && c.path === `${HP}/family-members/m-maya/upcoming-quests`);
  assert.ok(call, 'upcoming-quests was read for the viewed member');
  const rows = upcomingRows();
  assert.deepEqual(rows.map((li) => li.children[0].textContent), ['Sun 22 Nov — Feed the cat', 'Tue 24 Nov — Clean your room']);
  assert.deepEqual(rows.map((li) => walk(li).filter((n) => /\bbadge\b/.test(n.className || '')).map((n) => n.textContent)), [['Repeats'], []]);
  assert.equal(sectionNode(env.$app, 'Scheduled') !== null, true, 'Upcoming sits beside the schedule controls');
});

test('upcoming CLM-5: with nothing upcoming the member view says No upcoming quests.', async () => {
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  const ps = walk(upcomingNode()).filter((n) => n.tagName === 'P').map((n) => n.textContent);
  assert.deepEqual(ps, ['No upcoming quests.']);
  assert.equal(upcomingRows().length, 0);
});

test('upcoming CLM-5: a failed upcoming read shows an inline error in Upcoming only; the other sections still render', async () => {
  srv.upcoming = () => err(500, 'internal', 'boom');
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  assert.deepEqual(h3s(), ['Maya — 42 points']);
  assert.match(upcomingNode().textContent, /Could not load upcoming quests\. Reload to try again\./);
  assert.doesNotMatch(sectionNode(env.$app, 'Scheduled').textContent, /Could not load/);
  assert.match(sectionNode(env.$app, 'Scheduled').textContent, /No quests are scheduled\./);
  assert.doesNotMatch(sectionNode(env.$app, 'Points history').textContent, /Could not load/);
  assert.ok(walk(sectionNode(env.$app, 'Points history')).some((n) => n.tagName === 'TABLE'), 'history still renders');
});

test('upcoming CLM-2: in the admin view a quest name with markup shows as literal text and creates no element', async () => {
  const evil = '<img src=x onerror=alert(1)>';
  srv.upcoming = () => [200, { items: [{ schedule_id: 's1', quest_id: 'q1', quest_name: evil, next_date: '2026-11-22', repeat: false }] }];
  await loadApp();
  await openFamily();
  await click(buttons(env.$app, 'History')[0]);
  assert.equal(upcomingRows()[0].textContent, `Sun 22 Nov — ${evil}`);
  assert.equal(walk(upcomingNode()).filter((n) => n.tagName === 'IMG').length, 0);
  for (const n of walk(upcomingNode())) assert.equal(n.getAttribute?.('style') ?? null, null, 'no inline style');
});

// ── Vacations card ───────────────────────────────────────────────────────────

const TWO = [
  { id: 'm-maya', household_id: H, name: 'Maya', has_pin: false, points: 0 },
  { id: 'm-leo', household_id: H, name: 'Leo', has_pin: false, points: 0 },
];
const vacation = (id, start, end, memberIds) => ({ id, start_date: start, end_date: end, member_ids: memberIds, created_at: '2026-01-01T00:00:00Z' });
const vacationsCardNode = () => walk(env.$app).find((n) => n.tagName === 'H3' && n.textContent === 'Vacations').parentNode;
const vacationRows = () => walk(vacationsCardNode()).filter((n) => n.tagName === 'LI');
const vacationForm = () => walk(vacationsCardNode()).find((n) => n.tagName === 'FORM');
const vacationInput = (name) => walk(vacationForm()).find((n) => n.tagName === 'INPUT' && n.name === name);
const memberBox = (name) => walk(vacationForm()).find((n) => n.tagName === 'LABEL' && n.textContent === name).children.find((n) => n.tagName === 'INPUT');
const openUnlockedFamily = async () => {
  srv.adminPinSet = true;
  await loadApp();
  await openFamily();
  await unlock('9999');
};
const locked = () => assert.match(text(), /Enter the admin PIN to manage the family\./);

test('successful birthdays load leaves no failure diagnostic', async (t) => {
  const records = captureConsoleErrors(t);
  await openUnlockedFamily();
  assert.ok(calls.some(({ method, path }) => method === 'GET' && path === `${HP}/family-members/birthdays`));
  assert.deepEqual(records, []);
});

test('malformed birthday items report the native TypeError and retain the fixed fallback', async (t) => {
  srv.birthdays = () => [200, { items: { unexpected: 'fixture payload' } }];
  const records = captureConsoleErrors(t);
  await openUnlockedFamily();
  assert.deepEqual(records, [[{ operation: 'birthdays', cause: 'TypeError' }]]);
  assert.ok(walk(env.$app).some((node) => node.textContent === 'Could not load birthdays. Reload to try again.'));
  assert.match(text(), /Maya/);
  assert.match(vacationsCardNode().textContent, /No vacations yet\./);
});

test('vacations 2.1: with none the card says so and offers Start date, End date, a checkbox per member and Add vacation', async () => {
  srv.members = TWO;
  await loadApp();
  await openFamily();
  assert.equal(vacationsCardNode().children.some((n) => n.tagName === 'P' && n.textContent === 'No vacations yet.'), true);
  assert.equal(vacationRows().length, 0);
  assert.match(vacationForm().textContent, /Start date/);
  assert.match(vacationForm().textContent, /End date/);
  assert.equal(vacationInput('start_date').type, 'date');
  assert.equal(vacationInput('end_date').type, 'date');
  assert.deepEqual(walk(vacationForm()).filter((n) => n.tagName === 'INPUT' && n.type === 'checkbox').map((n) => n.value), ['m-maya', 'm-leo']);
  assert.equal(memberBox('Leo').type, 'checkbox');
  assert.equal(buttons(vacationForm(), 'Add vacation').length, 1);
  assert.equal(calls.some((c) => c.method === 'GET' && c.path === `${HP}/vacations`), true);
});

test('vacations 2.1: each vacation shows its dates and its members\' names', async () => {
  srv.members = TWO;
  srv.vacations = [vacation('v1', '2026-12-20', '2026-12-27', ['m-maya', 'm-leo']), vacation('v2', '2027-01-05', '2027-01-06', ['m-leo'])];
  await loadApp();
  await openFamily();
  assert.deepEqual(vacationRows().map((li) => li.children.slice(0, 2).map((n) => n.textContent)),
    [['2026-12-20 \u2013 2026-12-27', 'Maya, Leo'], ['2027-01-05 \u2013 2027-01-06', 'Leo']]);
  assert.doesNotMatch(vacationsCardNode().textContent, /No vacations yet\./);
});

test('vacations 2.1: with no family members the form is replaced by Add a family member first.', async () => {
  srv.members = [];
  await loadApp();
  await openFamily();
  assert.match(vacationsCardNode().textContent, /Add a family member first\./);
  assert.equal(vacationForm(), undefined);
  assert.equal(buttons(vacationsCardNode(), 'Add vacation').length, 0);
});

test('vacations 2.2: Add vacation POSTs {start_date, end_date, member_ids} with X-Admin-PIN and the list shows the new vacation', async () => {
  srv.members = TWO;
  srv.createVacation = (q) => {
    const v = vacation('v-new', q.body.start_date, q.body.end_date, q.body.member_ids);
    srv.vacations = [...srv.vacations, v];
    return [201, v];
  };
  await openUnlockedFamily();
  vacationInput('start_date').value = '2026-12-20';
  vacationInput('end_date').value = '2026-12-27';
  memberBox('Leo').checked = true;
  await submit(vacationForm());
  const post = calls.find((c) => c.method === 'POST' && c.path === `${HP}/vacations`);
  assert.deepEqual(post.body, { start_date: '2026-12-20', end_date: '2026-12-27', member_ids: ['m-leo'] });
  assert.equal(post.headers['X-Admin-PIN'], '9999');
  assert.deepEqual(vacationRows().map((li) => li.children.slice(0, 2).map((n) => n.textContent)), [['2026-12-20 \u2013 2026-12-27', 'Leo']]);
});

test('vacations 2.2: a refusal shows the server\'s text inline and keeps the dates and ticked members; nothing is validated client side', async () => {
  srv.members = TWO;
  srv.createVacation = () => [422, { error: { code: 'validation_failed', message: 'One or more fields are invalid.', fields: { start_date: 'Start date must be today or later.' } } }];
  await loadApp();
  await openFamily();
  vacationInput('start_date').value = '2020-01-01';
  vacationInput('end_date').value = '2019-01-01';
  memberBox('Maya').checked = true;
  await submit(vacationForm());
  const alert = walk(vacationForm()).find((n) => n.getAttribute('role') === 'alert');
  assert.equal(alert.textContent, 'Start date must be today or later.');
  assert.equal(vacationInput('start_date').value, '2020-01-01');
  assert.equal(vacationInput('end_date').value, '2019-01-01');
  assert.equal(memberBox('Maya').checked, true);
  assert.equal(memberBox('Leo').checked, false);
  assert.equal(calls.filter((c) => c.method === 'POST' && c.path === `${HP}/vacations`).length, 1);
});

test('vacations 2.2: an empty member list is sent as is and the server\'s refusal is shown', async () => {
  srv.members = TWO;
  srv.createVacation = () => [422, { error: { code: 'validation_failed', message: 'One or more fields are invalid.', fields: { member_ids: 'Pick at least one member.' } } }];
  await loadApp();
  await openFamily();
  await submit(vacationForm());
  const post = calls.find((c) => c.method === 'POST' && c.path === `${HP}/vacations`);
  assert.deepEqual(post.body, { start_date: '', end_date: '', member_ids: [] });
  assert.match(vacationForm().textContent, /Pick at least one member\./);
});

test('vacations 2.3: Remove confirms with Sure?, DELETEs the vacation with X-Admin-PIN and the row disappears', async () => {
  srv.members = TWO;
  srv.vacations = [vacation('v1', '2026-12-20', '2026-12-27', ['m-maya']), vacation('v2', '2027-01-05', '2027-01-06', ['m-leo'])];
  await openUnlockedFamily();
  const remove = buttons(vacationRows()[0], 'Remove')[0];
  await click(remove);
  assert.equal(remove.textContent, 'Sure?');
  assert.equal(calls.filter((c) => c.method === 'DELETE').length, 0, 'first click only arms');
  await click(remove);
  const del = calls.filter((c) => c.method === 'DELETE');
  assert.deepEqual(del.map((c) => c.path), [`${HP}/vacations/v1`]);
  assert.equal(del[0].headers['X-Admin-PIN'], '9999');
  assert.deepEqual(vacationRows().map((li) => li.children[0].textContent), ['2027-01-05 \u2013 2027-01-06']);
});

test('vacations 2.4: a wrong_pin on the vacations load returns the tab to its unlock form', async () => {
  srv.members = TWO;
  srv.listVacations = () => err(403, 'wrong_pin', 'Wrong PIN.');
  await openUnlockedFamily();
  locked();
  assert.equal(walk(env.$app).some((n) => n.tagName === 'H3' && n.textContent === 'Vacations'), false);
});

test('vacations 2.4: a wrong_pin on Add vacation returns the tab to its unlock form', async () => {
  srv.members = TWO;
  srv.createVacation = () => err(403, 'wrong_pin', 'Wrong PIN.');
  await openUnlockedFamily();
  await submit(vacationForm());
  locked();
  assert.equal(walk(env.$app).some((n) => n.tagName === 'H3' && n.textContent === 'Vacations'), false);
});

test('vacations 2.4: an admin_pin_required on Remove returns the tab to its unlock form', async () => {
  srv.members = TWO;
  srv.vacations = [vacation('v1', '2026-12-20', '2026-12-27', ['m-maya'])];
  srv.deleteVacation = () => err(403, 'admin_pin_required', 'Admin PIN required.');
  await openUnlockedFamily();
  const remove = buttons(vacationRows()[0], 'Remove')[0];
  await click(remove);
  await click(remove);
  locked();
  assert.equal(walk(env.$app).some((n) => n.tagName === 'H3' && n.textContent === 'Vacations'), false);
});

test('vacations 2.4: any other failure of the vacations load shows an inline error in the card and the rest of the tab renders', async () => {
  srv.members = TWO;
  srv.listVacations = () => err(500, 'internal', 'boom');
  await loadApp();
  await openFamily();
  assert.match(vacationsCardNode().textContent, /Could not load vacations\. Reload to try again\./);
  assert.doesNotMatch(vacationsCardNode().textContent, /No vacations yet\./);
  assert.equal(buttons(env.$app, 'History').length, 2, 'the family list still renders');
  assert.equal(buttons(env.$app, 'Add member').length, 1);
  assert.match(text(), /Admin PIN/);
});

// holdGet stalls the next GET of path until release() is called, then answers it
// as the server would: the read is in flight while the test acts.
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
  vacationInput('start_date').value = '2026-12-20';
  vacationInput('end_date').value = '2026-12-27';
  memberBox('Leo').checked = true;
  await submit(vacationForm());
};
const stubCreateOK = () => {
  srv.createVacation = (q) => {
    const v = vacation('v-new', q.body.start_date, q.body.end_date, q.body.member_ids);
    srv.vacations = [...srv.vacations, v];
    return [201, v];
  };
};

test('vacations 2.4: a refresh that answers after a refused PIN does not paint the card over the unlock form', async () => {
  srv.members = TWO;
  srv.vacations = [vacation('v1', '2026-12-01', '2026-12-02', ['m-maya'])];
  stubCreateOK();
  srv.deleteVacation = () => err(403, 'wrong_pin', 'Wrong PIN.');
  await openUnlockedFamily();
  const oldRemove = buttons(vacationRows()[0], 'Remove')[0];
  const hold = holdGet(`${HP}/vacations`);
  await addVacation(); // the post-Add refresh is now in flight, its vacations GET held
  assert.equal(hold.isHeld(), true);
  await click(oldRemove);
  await click(oldRemove); // confirmed: the DELETE is refused with wrong_pin
  locked();
  await hold.release();
  locked();
  assert.equal(walk(env.$app).some((n) => n.tagName === 'H3' && n.textContent === 'Vacations'), false);
  assert.equal(walk(env.$app).some((n) => n.tagName === 'FORM' && n.textContent.includes('Add vacation')), false);
});

test('vacations 2.4: a tab load that answers after a member view opened does not replace the view', async () => {
  srv.members = TWO;
  stubCreateOK();
  await openUnlockedFamily();
  const hold = holdGet(`${HP}/vacations`);
  await addVacation();
  await click(buttons(env.$app, 'History')[0]);
  assert.match(text(), /Points history/);
  await hold.release();
  assert.match(text(), /Points history/);
  assert.equal(walk(env.$app).some((n) => n.tagName === 'H3' && n.textContent === 'Vacations'), false);
});

test('vacations 2.2: after a successful Add the form stays unsubmittable until the refresh replaces it: one POST', async () => {
  srv.members = TWO;
  stubCreateOK();
  await openUnlockedFamily();
  const hold = holdGet(`${HP}/vacations`);
  await addVacation();
  assert.equal(hold.isHeld(), true);
  assert.equal(buttons(vacationForm(), 'Add vacation')[0].disabled, true);
  await submit(vacationForm()); // a second click (or Enter) while the refresh is pending
  assert.equal(calls.filter((c) => c.method === 'POST' && c.path === `${HP}/vacations`).length, 1);
  await hold.release();
  assert.equal(calls.filter((c) => c.method === 'POST' && c.path === `${HP}/vacations`).length, 1);
  assert.equal(vacationRows().length, 1, 'the refreshed list shows the new vacation');
  assert.equal(buttons(vacationForm(), 'Add vacation')[0].disabled, false, 'the replacing form is usable');
});

test('vacations 2.2: a 404 on Add shows its message inline, keeps the dates and ticked members and re-enables Add', async () => {
  srv.members = TWO;
  srv.createVacation = () => err(404, 'not_found', 'Member not found.');
  await openUnlockedFamily();
  await addVacation();
  const alert = walk(vacationForm()).find((n) => n.getAttribute('role') === 'alert');
  assert.equal(alert.textContent, 'Member not found.');
  assert.equal(vacationInput('start_date').value, '2026-12-20');
  assert.equal(vacationInput('end_date').value, '2026-12-27');
  assert.equal(memberBox('Leo').checked, true);
  assert.equal(buttons(vacationForm(), 'Add vacation')[0].disabled, false);
});
