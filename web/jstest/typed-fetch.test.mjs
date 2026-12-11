// Unit tests of installTypedFetch and deliberatelyMalformed (claims 1.4, 1.6):
// the real wrapper over the real routed fetch stub and the real contract.
// A violation provoked on purpose is drained with takeViolations(); the
// afterEach in typed-fetch.mjs fails any test that leaves one behind.
// Run: node --test web/jstest/typed-fetch.test.mjs

import { test } from 'node:test';
import assert from 'node:assert/strict';
import { installTypedFetch, typedRoutes, deliberatelyMalformed, takeViolations } from './typed-fetch.mjs';
import { REAL as REAL_CONTRACT } from './wire-check.mjs';

const HP = '/households/h1';
const send = (method, path, body) => fetch(`/api/v1${path}`, {
  method, headers: {}, body: body === undefined ? undefined : JSON.stringify(body),
});

test('a conforming request and fixture record nothing', async () => {
  installTypedFetch({ [`POST ${HP}/rewards`]: () => [201, { id: 'r1', cost: 5 }] });
  const r = await send('POST', `${HP}/rewards`, { description: 'x', cost: 5 });
  assert.equal(r.status, 201);
  assert.deepEqual(takeViolations(), []);
});

test('an undeclared request key and a wrong request kind are recorded', async () => {
  installTypedFetch({ [`POST ${HP}/rewards`]: () => [201, { id: 'r1' }] });
  await send('POST', `${HP}/rewards`, { description: 'x', cost: 5, nope: 1 });
  await send('POST', `${HP}/rewards`, { description: 7 });
  assert.deepEqual(takeViolations(), [
    `POST ${HP}/rewards request body.nope: undeclared key in rewardRequest`,
    `POST ${HP}/rewards request body.description: expected string, got integer`,
  ]);
});

test('a listed as-typed field takes any string; an unlisted integer field does not', async () => {
  installTypedFetch({
    [`POST ${HP}/rewards`]: () => [201, { id: 'r1' }],
    [`POST ${HP}/family-members/m1/points-adjustments`]: () => [200, { id: 'm1' }],
  });
  await send('POST', `${HP}/rewards`, { description: 'x', cost: 'abc' });
  assert.deepEqual(takeViolations(), []);
  await send('POST', `${HP}/family-members/m1/points-adjustments`, { points: '', reason: 'r' });
  assert.deepEqual(takeViolations(), [`POST ${HP}/family-members/m1/points-adjustments request body.points: expected integer, got string`]);
});

test('an undeclared or wrong-kind 2xx fixture is recorded, an error status is not checked', async () => {
  installTypedFetch({
    [`GET ${HP}/rewards`]: () => [200, { items: [{ id: 'r1', bogus: 1 }] }],
    [`GET ${HP}/rewards/r1`]: () => [200, { cost: 'five' }],
    [`GET ${HP}/rewards/r2`]: () => [404, { anything: 'goes' }],
  });
  await send('GET', `${HP}/rewards`);
  await send('GET', `${HP}/rewards/r1`);
  await send('GET', `${HP}/rewards/r2`);
  assert.deepEqual(takeViolations(), [
    `GET ${HP}/rewards response 200 body.items[0].bogus: undeclared key in rewardJSON`,
    `GET ${HP}/rewards/r1 response 200 body.cost: expected integer, got string`,
  ]);
});

test('204 null passes on a route with a response type; a 200 null there and a body on a null-response route do not', async () => {
  installTypedFetch({
    [`POST ${HP}/admin-pin/verify`]: () => [204, null],
    [`GET ${HP}/rewards`]: () => [200, null],
    [`DELETE ${HP}/rewards/r1`]: () => [200, { ok: true }],
  });
  await send('POST', `${HP}/admin-pin/verify`, { pin: '1' });
  assert.deepEqual(takeViolations(), []);
  await send('GET', `${HP}/rewards`);
  await send('DELETE', `${HP}/rewards/r1`);
  assert.deepEqual(takeViolations(), [
    `GET ${HP}/rewards response 200 body: null at status 200 on a route whose response is @listResponse[rewardJSON]`,
    `DELETE ${HP}/rewards/r1 response 200 body: 2xx body on a route with no response type must be null`,
  ]);
});

test('a handler for a route missing from API_ROUTES is recorded at install, whether or not a request reaches it', async () => {
  const routes = { [`GET ${HP}/no-such-route`]: () => [200, {}], [`GET ${HP}/unused`]: () => [200, {}], [`GET ${HP}/rewards`]: () => [200, { items: [] }] };
  installTypedFetch(routes);
  assert.deepEqual(takeViolations(), [
    `GET ${HP}/no-such-route: handler registered for a route missing from API_ROUTES`,
    `GET ${HP}/unused: handler registered for a route missing from API_ROUTES`,
  ]);
  const r = await send('GET', `${HP}/no-such-route`);
  assert.equal(r.status, 200, 'the stub still answers');
  assert.deepEqual(takeViolations(), [], 'reported once, not again per request');
});

test('a plain routes object is frozen at install, so a later addition cannot go unseen', () => {
  const routes = { [`GET ${HP}/rewards`]: () => [200, { items: [] }] };
  installTypedFetch(routes);
  assert.throws(() => { routes[`GET ${HP}/added-later`] = () => [200, {}]; }, TypeError);
  assert.deepEqual(takeViolations(), []);
});

// The suites' style: a setup builds the registry from a routes() function and
// keeps it as srv.extra; a test adds a fallback for a branch it never takes.
test('an unknown route added to the registry after install is recorded when it is added, with no request', async () => {
  const srv = {};
  const routes = () => ({ [`GET ${HP}/rewards`]: () => [200, { items: [] }] });
  srv.extra = typedRoutes(routes());
  installTypedFetch(srv.extra);
  assert.deepEqual(takeViolations(), []);
  srv.extra[`GET ${HP}/rewardz`] = () => [200, { items: [] }];
  Object.defineProperty(srv.extra, `POST ${HP}/no-such/{id}`, { value: () => [204, null], configurable: true });
  srv.extra[`GET ${HP}/rewards/r1`] = () => [200, { id: 'r1' }];
  assert.deepEqual(takeViolations(), [
    `GET ${HP}/rewardz: handler registered for a route missing from API_ROUTES`,
    `POST ${HP}/no-such/{id}: handler registered for a route missing from API_ROUTES`,
  ]);
  srv.extra[`GET ${HP}/rewardz`] = () => [200, {}];
  assert.deepEqual(takeViolations(), [], 'reported once per key');
});

test('an unknown key in the initial registry is recorded when the registry is made', () => {
  typedRoutes({ [`GET ${HP}/family-members/{memberID}/pointz`]: () => [200, { items: [] }] });
  assert.deepEqual(takeViolations(), [`GET ${HP}/family-members/{memberID}/pointz: handler registered for a route missing from API_ROUTES`]);
});

test('a pattern key answers every path of its shape, is checked, and an exact key wins over it', async () => {
  const srv = typedRoutes({
    [`GET ${HP}/family-members/{memberID}/points-history`]: (q) => [200, { items: [], member: q.path.split('/')[4] }],
  });
  installTypedFetch(srv);
  srv[`GET ${HP}/family-members/m2/points-history`] = () => [200, { items: [] }];
  const r1 = await send('GET', `${HP}/family-members/m1/points-history`);
  assert.equal(r1.status, 200);
  assert.deepEqual(await r1.json(), { items: [], member: 'm1' });
  assert.deepEqual(takeViolations(), [`GET ${HP}/family-members/m1/points-history response 200 body.member: undeclared key in listResponse[pointsAwardJSON]`]);
  await send('GET', `${HP}/family-members/m2/points-history`);
  assert.deepEqual(takeViolations(), [], 'the exact key answered');
  assert.equal((await send('GET', `${HP}/family-members/m1/reward-history`)).status, 404);
});

test('a registry carries its contract: installing it under another contract throws', () => {
  const registry = typedRoutes({});
  assert.throws(() => installTypedFetch(registry, { ...REAL_CONTRACT }), /carries its own contract/);
});

test('a request violation is recorded before the handler runs, so a throwing stub cannot hide it', async () => {
  installTypedFetch({ [`POST ${HP}/rewards`]: () => { throw new Error('network down'); } });
  await assert.rejects(send('POST', `${HP}/rewards`, { description: 7 }), /network down/);
  assert.deepEqual(takeViolations(), [`POST ${HP}/rewards request body.description: expected string, got integer`]);
});

test('a request with no stub handler gets a 404 and its body is not checked', async () => {
  const calls = installTypedFetch({});
  const r = await send('POST', `${HP}/rewards`, { nope: 1 });
  assert.equal(r.status, 404);
  assert.deepEqual(calls.map((c) => c.body), [{ nope: 1 }]);
  assert.deepEqual(takeViolations(), []);
});

test('a violation is recorded even when the client swallows the failed request', async () => {
  installTypedFetch({ [`POST ${HP}/rewards`]: () => [201, { bogus: 1 }] });
  await send('POST', `${HP}/rewards`, { nope: 1 }).then(() => { throw new Error('client swallows'); }).catch(() => {});
  assert.equal(takeViolations().length, 2);
});

test('a changed contract makes a conforming-before fixture fail', async () => {
  const types = structuredClone((await import('../app/js/contract.gen.js')).API_TYPES);
  delete types.rewardRequest.cost;
  const { REAL } = await import('./wire-check.mjs');
  installTypedFetch({ [`POST ${HP}/rewards`]: () => [201, {}] }, { ...REAL, types });
  await send('POST', `${HP}/rewards`, { description: 'x', cost: 5 });
  assert.deepEqual(takeViolations(), [`POST ${HP}/rewards request body.cost: undeclared key in rewardRequest`]);
});

test('1.6 deliberatelyMalformed exempts exactly the tagged body; an identical untagged body is reported', async () => {
  const shape = () => ({ items: { unexpected: 'fixture payload' } });
  const tagged = deliberatelyMalformed(shape(), 'the client must cope with a non-array items');
  installTypedFetch({ [`GET ${HP}/rewards`]: () => [200, tagged], [`GET ${HP}/vacations`]: () => [200, shape()] });
  await send('GET', `${HP}/rewards`);
  assert.deepEqual(takeViolations(), []);
  await send('GET', `${HP}/vacations`);
  assert.deepEqual(takeViolations(), [`GET ${HP}/vacations response 200 body.items: expected [@vacationJSON], got object`]);
});

test('1.6 deliberatelyMalformed does not exempt the request check of the same route', async () => {
  const tagged = deliberatelyMalformed({ items: 1 }, 'bad reply on purpose');
  installTypedFetch({ [`POST ${HP}/rewards`]: () => [201, tagged] });
  await send('POST', `${HP}/rewards`, { nope: 1 });
  assert.deepEqual(takeViolations(), [`POST ${HP}/rewards request body.nope: undeclared key in rewardRequest`]);
});

test('1.6 deliberatelyMalformed without a reason throws, and tags nothing', () => {
  const body = { items: {} };
  for (const why of [undefined, null, '', '   ', 5]) assert.throws(() => deliberatelyMalformed(body, why), /needs a reason/);
  assert.throws(() => deliberatelyMalformed(null, 'why'), /object or array/);
  assert.throws(() => deliberatelyMalformed('text', 'why'), /object or array/);
});
