// Unit tests of the wire checkers (claims 1.4, 1.5, 1.7): the real checkers over
// the real generated contract, and over copies of the real API_TYPES with one
// field changed. Run: node --test web/jstest/wire-check.test.mjs

import { test } from 'node:test';
import assert from 'node:assert/strict';
import { API_ROUTES, API_TYPES } from '../app/js/contract.gen.js';
import { REAL, ASTYPED, findRoute, checkRequest, checkResponse } from './wire-check.mjs';

const HP = '/households/h1';
const route = (method, path) => {
  const found = findRoute(method, path);
  assert.ok(found, `${method} ${path} is in API_ROUTES`);
  return found.route;
};
const req = (method, path, body, contract = REAL) => checkRequest(route(method, path), body, contract);
const res = (method, path, status, body, contract = REAL) => checkResponse(route(method, path), status, body, contract);

// withType returns REAL with one field of one API_TYPES entry changed
// (spec === undefined removes it; `to` renames it).
function withType(type, field, spec, to) {
  const types = structuredClone(API_TYPES);
  delete types[type][field];
  if (to !== undefined) types[type][to] = spec;
  else if (spec !== undefined) types[type][field] = spec;
  return { ...REAL, types };
}

test('findRoute: the most literal pattern wins and an unknown route is null', () => {
  assert.equal(findRoute('GET', `${HP}/family-members/birthdays`).key, 'GET /households/{householdID}/family-members/birthdays');
  assert.equal(findRoute('GET', `${HP}/family-members/m1`).key, 'GET /households/{householdID}/family-members/{memberID}');
  assert.equal(findRoute('POST', `${HP}/quests/from-library`).key, 'POST /households/{householdID}/quests/from-library');
  assert.equal(findRoute('PATCH', `${HP}/quests`), null);
  assert.equal(findRoute('GET', '/nope'), null);
});

test('1.4 request: a declared body passes; an undeclared key or a wrong kind is reported', () => {
  assert.deepEqual(req('POST', `${HP}/rewards`, { description: '$5', cost: 5 }), []);
  assert.deepEqual(req('POST', `${HP}/rewards`, { description: '$5' }), [], 'a missing key is allowed');
  assert.deepEqual(req('POST', `${HP}/rewards`, { description: '$5', cost: 5, extra: 1 }), ['body.extra: undeclared key in rewardRequest']);
  assert.deepEqual(req('POST', `${HP}/rewards`, { description: 5, cost: 5 }), ['body.description: expected string, got integer']);
  assert.deepEqual(req('POST', `${HP}/rewards`, { description: '$5', cost: 1.5 }), ['body.cost: expected integer, got number']);
  assert.deepEqual(req('POST', `${HP}/family-members/m1/verify`, { pin: null }), ['body.pin: expected string, got null']);
  assert.deepEqual(req('POST', `${HP}/quests/q1/done`, { member_id: 'm', pin: null }), [], 'a nullable field takes null');
  assert.deepEqual(req('POST', `${HP}/vacations`, { start_date: 'a', end_date: 'b', member_ids: ['x', 2] }), ['body.member_ids[1]: expected string, got integer']);
  assert.deepEqual(req('POST', `${HP}/quest-completions/c1/approve`, {}), []);
  assert.deepEqual(req('POST', `${HP}/quest-completions/c1/approve`, { x: 1 }), ['body.x: undeclared key in emptyBody']);
  assert.deepEqual(req('POST', `${HP}/quest-completions/c1/approve`, [1]), ['body: expected @emptyBody, got array']);
  assert.deepEqual(req('POST', `${HP}/quests/q1/done`, 'x'), ['body: expected @questActionRequest, got string']);
});

test('1.4 request: a body to a route with no request type is reported; no body passes', () => {
  assert.deepEqual(req('DELETE', `${HP}/quests/q1`, undefined), []);
  assert.deepEqual(req('DELETE', `${HP}/quests/q1`, {}), ['body: sent to a route with no request type']);
});

test('1.4 response: partial fixtures pass; undeclared keys and wrong kinds fail at any depth', () => {
  assert.deepEqual(res('GET', `${HP}/rewards`, 200, { items: [{ id: 'r1', cost: 5 }] }), []);
  assert.deepEqual(res('GET', `${HP}/rewards`, 200, { items: [{ id: 'r1', cost: 5, nope: 1 }] }), ['body.items[0].nope: undeclared key in rewardJSON']);
  assert.deepEqual(res('GET', `${HP}/rewards`, 200, { items: [{ cost: '5' }] }), ['body.items[0].cost: expected integer, got string']);
  assert.deepEqual(res('GET', `${HP}/rewards`, 200, { items: { a: 1 } }), ['body.items: expected [@rewardJSON], got object']);
  assert.deepEqual(res('GET', `${HP}/rewards`, 200, { items: [null] }), ['body.items[0]: expected @rewardJSON, got null']);
  assert.deepEqual(res('GET', `${HP}/quests`, 200, { items: [], next_offset: null }), []);
  assert.deepEqual(res('POST', '/auth/refresh', 200, { user: { id: 'u', email_verified: 'yes' } }), ['body.user.email_verified: expected bool, got string']);
  assert.deepEqual(res('GET', `${HP}/quests/pending`, 200, { items: [{ completion_id: 'c', word: null }] }), []);
});

test('1.4 response: undefined values are dropped as JSON.stringify does', () => {
  assert.deepEqual(res('GET', `${HP}/rewards`, 200, { items: [{ id: 'r1', nope: undefined }] }), []);
});

test('1.4 response: 204 null always passes; a non-204 null needs a null-response route; a body on a null-response route must be null', () => {
  assert.deepEqual(res('POST', `${HP}/admin-pin/verify`, 204, null), [], '204 null on a route with a response type');
  assert.deepEqual(res('DELETE', `${HP}/quests/q1`, 204, null), []);
  assert.deepEqual(res('GET', `${HP}/rewards`, 200, null), ['body: null at status 200 on a route whose response is @listResponse[rewardJSON]']);
  assert.deepEqual(res('GET', `${HP}/rewards`, 201, undefined), ['body: null at status 201 on a route whose response is @listResponse[rewardJSON]']);
  assert.deepEqual(res('DELETE', `${HP}/quests/q1`, 200, null), []);
  assert.deepEqual(res('DELETE', `${HP}/quests/q1`, 200, { ok: true }), ['body: 2xx body on a route with no response type must be null']);
  assert.deepEqual(res('DELETE', `${HP}/quests/q1`, 204, { ok: true }), ['body: 2xx body on a route with no response type must be null']);
});

test('1.5 asTyped: any string is accepted on every listed pair and only there', () => {
  const pairs = Object.entries(ASTYPED).flatMap(([type, fields]) => fields.map((f) => [type, f]));
  assert.equal(pairs.length, 8, 'the closed list: 6 quest fields, comboRequest.bonus_points, rewardRequest.cost');
  const routeOf = { questRequest: ['POST', `${HP}/quests`], comboRequest: ['POST', `${HP}/combos`], rewardRequest: ['POST', `${HP}/rewards`] };
  for (const [type, field] of pairs) {
    const [method, path] = routeOf[type];
    for (const v of ['', '  ', 'abc', '12']) assert.deepEqual(req(method, path, { [field]: v }), [], `${type}.${field} takes ${JSON.stringify(v)}`);
    for (const v of [true, {}, [], 1.5]) assert.equal(req(method, path, { [field]: v }).length, 1, `${type}.${field} refuses ${JSON.stringify(v)}`);
  }
});

test('1.5 asTyped: every listed pair names a real integer request field of the type', () => {
  for (const [type, fields] of Object.entries(ASTYPED)) {
    assert.ok(API_TYPES[type], `${type} is in API_TYPES`);
    assert.ok(Object.values(API_ROUTES).some((r) => r.request === `@${type}`), `${type} is a route's request type`);
    for (const f of fields) assert.match(API_TYPES[type][f] ?? '', /^integer(\|null)?$/, `${type}.${f}`);
  }
});

test('1.5 asTyped: a string on any other integer request field fails, and the allowance does not cover responses', () => {
  const unlisted = [];
  for (const [name, def] of Object.entries(API_TYPES)) {
    if (!name.endsWith('Request')) continue;
    for (const [f, spec] of Object.entries(def)) {
      if (!spec.split('|').includes('integer')) continue;
      if ((ASTYPED[name] || []).includes(f)) continue;
      unlisted.push([name, f.replace(/\?$/, '')]);
    }
  }
  assert.deepEqual(unlisted.map((p) => p.join('.')).sort(), ['pointsAdjustmentRequest.points', 'wordOfTheDayRequest.points', 'wordOfTheDayRequest.streak_bonus']);
  assert.deepEqual(req('POST', `${HP}/family-members/m1/points-adjustments`, { points: '5', reason: 'r' }), ['body.points: expected integer, got string']);
  assert.deepEqual(req('PUT', `${HP}/word-of-the-day`, { points: '' }), ['body.points: expected integer|null, got string']);
  assert.deepEqual(req('PUT', `${HP}/word-of-the-day`, { streak_bonus: 'x' }), ['body.streak_bonus: expected integer|null, got string']);
  assert.deepEqual(res('GET', `${HP}/quests/q1`, 200, { points: '' }), ['body.points: expected integer, got string']);
  assert.deepEqual(res('GET', `${HP}/quests/q1`, 200, { min_age: 'abc' }), ['body.min_age: expected integer|null, got string']);
});

test('1.5 asTyped: the allowance applies to a direct field of the listed type only, not a nested one with the same name', () => {
  const contract = {
    routes: { 'POST /w': { request: '@wrapper', response: null } },
    types: { wrapper: { inner: '@leaf', cost: 'integer' }, leaf: { cost: 'integer' } },
    asTyped: { wrapper: ['cost'] },
  };
  assert.deepEqual(checkRequest(contract.routes['POST /w'], { cost: 'abc' }, contract), []);
  assert.deepEqual(checkRequest(contract.routes['POST /w'], { inner: { cost: 'abc' } }, contract), ['body.inner.cost: expected integer, got string']);
});

test('1.7 a renamed field fails the body or fixture that used the old name', () => {
  const renamed = withType('rewardRequest', 'cost', 'integer', 'price');
  assert.deepEqual(req('POST', `${HP}/rewards`, { description: 'x', cost: 5 }, renamed), ['body.cost: undeclared key in rewardRequest']);
  assert.deepEqual(req('POST', `${HP}/rewards`, { description: 'x', price: 5 }, renamed), []);
  const renamedJSON = withType('rewardJSON', 'cost', 'integer', 'price');
  assert.deepEqual(res('GET', `${HP}/rewards/r1`, 200, { id: 'r1', cost: 5 }, renamedJSON), ['body.cost: undeclared key in rewardJSON']);
});

test('1.7 a removed field fails the body or fixture that used it', () => {
  const removed = withType('questActionRequest', 'pin');
  assert.deepEqual(req('POST', `${HP}/quests/q1/done`, { member_id: 'm', pin: null }, removed), ['body.pin: undeclared key in questActionRequest']);
  const removedJSON = withType('memberResponse', 'points_percent');
  assert.deepEqual(res('GET', `${HP}/family-members/m1`, 200, { id: 'm', points_percent: 5 }, removedJSON), ['body.points_percent: undeclared key in memberResponse']);
});

test('1.7 a retyped field fails the body or fixture that used the old kind', () => {
  const retyped = withType('adminPinRequest', 'pin', 'integer');
  assert.deepEqual(req('PUT', `${HP}/admin-pin`, { pin: '1234' }, retyped), ['body.pin: expected integer, got string']);
  const retypedJSON = withType('questJSON', 'name', 'integer');
  assert.deepEqual(res('GET', `${HP}/quests/q1`, 200, { name: 'Feed' }, retypedJSON), ['body.name: expected integer, got string']);
  const nowNullable = withType('adminPinRequest', 'pin', 'string|null');
  assert.deepEqual(req('PUT', `${HP}/admin-pin`, { pin: null }, nowNullable), []);
  assert.equal(req('PUT', `${HP}/admin-pin`, { pin: null }).length, 1, 'the real type refuses null');
});

test('1.7 a route whose response type changed to another type fails the old fixture', () => {
  const changed = { request: null, response: '@userJSON' };
  assert.deepEqual(checkResponse(changed, 200, { id: 'r1', cost: 5 }), ['body.cost: undeclared key in userJSON']);
});
