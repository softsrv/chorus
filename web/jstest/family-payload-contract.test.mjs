import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { checkFamilyRequest, checkFamilyResponse } from './family-payload-contract.mjs';
import { FAMILY_MEMBER, familyQuest } from './family-app-boot.mjs';

const hp = '/households/h-1';
const quest = `POST ${hp}/quests`;
const approve = `POST ${hp}/quest-completions/c-1/approve`;
const adjustment = `POST ${hp}/family-members/m-1/points-adjustments`;

for (const [route, json, expected] of [
  [`${quest}?view=full`, '{"points":2,"min_age":null}'],
  [quest, '{}'],
  [approve, '{}'],
  [approve, undefined],
  [approve, '{"points":2}', /body\.points: undeclared field/],
  [quest, undefined, /body: expected object/],
  [quest, '{', /body: malformed JSON/],
  [quest, 'null', /body: expected object/],
  [quest, '{"points":2.5}', /body\.points: expected integer/],
  [quest, '{"points":"2"}', /body\.points: expected integer/],
  [adjustment, '{"points":null}', /body\.points: expected integer/],
  [`POST ${hp}/rewards`, '{"points":2}', /body\.points: undeclared field/],
  [`GET ${hp}/quests`, '{}', /body: expected no request body/],
  [`GET ${hp}/not-a-route`, undefined, /route not in generated contract/],
]) {
  test(`request contract: ${route} with ${json}`, () => {
    const parse = () => json === undefined ? undefined : JSON.parse(json);
    const check = () => checkFamilyRequest(route, parse);
    if (expected) assert.throws(check, expected);
    else assert.deepEqual(check(), parse());
  });
}

const verifyPin = `POST ${hp}/admin-pin/verify`;
const noContent = 'POST /auth/reset-password';
const quests = `GET ${hp}/quests`;
const calendar = `GET ${hp}/calendar`;
const errorReply = { error: { code: 'validation_failed', message: 'Check the fields.' } };
const q = familyQuest('q-1', 'Mow the lawn');
for (const [name, route, status, body, expected] of [
  ['literal route wins over member ID', `GET ${hp}/family-members/birthdays`, 200, { items: [{ age: null, birthday: null, member_id: 'm-1' }] }],
  ['member route still matches', `GET ${hp}/family-members/m-1`, 200, FAMILY_MEMBER],
  ['nested item and nullable offset', `${quests}?limit=20`, 200, { items: [q], next_offset: null }],
  ['wrong nested type', quests, 200, { items: [{ ...q, member_stars: [{ member_id: 'm-1', points: '3', streak_bonus: 1 }] }], next_offset: 20 }, /body\.items\[0\]\.member_stars\[0\]\.points: expected integer/],
  ['missing required nullable field', quests, 200, { items: [] }, /body\.next_offset: missing field/],
  ['undeclared response field', adjustment, 200, { ...FAMILY_MEMBER, pin: 'test' }, /body\.pin: undeclared field/],
  ['optional omitted', calendar, 200, { status: 'not_connected' }],
  ['optional nullable present', calendar, 200, { status: 'connected', set_by: null }],
  ['optional but not nullable', calendar, 200, { status: 'connected', calendar_id: null }, /body\.calendar_id: expected string/],
  ['no content', noContent, 204, null],
  ['no content cannot carry JSON', noContent, 204, {}, /body: expected null for 204/],
  ['no-content route cannot return 200', noContent, 200, null, /status: expected 204/],
  ['empty JSON is content', verifyPin, 200, {}],
  ['empty JSON route cannot return 204', verifyPin, 204, null, /status: expected JSON/],
  ['error replaces success shape', adjustment, 422, errorReply],
  ['error on a no-content route', noContent, 500, errorReply],
  ['error with a string-valued field map', adjustment, 422, { error: { ...errorReply.error, fields: { points: 'too many' } } }],
  ['wrong error field value', adjustment, 422, { error: { ...errorReply.error, fields: { points: 2 } } }, /body\.error\.fields\.points: expected string/],
  ['required error message', adjustment, 422, { error: { code: 'validation_failed' } }, /body\.error\.message: missing field/],
  ['success payload on error status', adjustment, 422, FAMILY_MEMBER, /undeclared field/],
]) {
  test(`response contract: ${name}`, () => {
    const check = () => checkFamilyResponse(route, status, body);
    if (expected) assert.throws(check, expected);
    else assert.doesNotThrow(check);
  });
}

function runChild(mode) {
  const env = { ...process.env, FAMILY_PAYLOAD_CASE: mode };
  // A child test runner must not think it's already a worker of this runner.
  delete env.NODE_TEST_CONTEXT;
  const child = fileURLToPath(new URL('./fixtures/family-payload-child.mjs', import.meta.url));
  const { status, stdout, stderr, error } = spawnSync(process.execPath, ['--test', '--test-reporter=tap', child], {
    env, encoding: 'utf8', timeout: 10_000,
  });
  assert.ifError(error);
  return { status, output: `${stdout}\n${stderr}` };
}

test('a valid family payload passes in the child', () => {
  const { status, output } = runChild('valid');
  assert.equal(status, 0, output);
  assert.match(output, /^ok \d+ - payload under test$/m);
});

test('a request type flip fails the child even after the app handles fetch rejection', () => {
  const { status, output } = runChild('request');
  assert.equal(status, 1, output);
  assert.match(output, /^not ok \d+ - payload under test$/m);
  assert.ok(output.includes(`Family payload request ${adjustment}: body.points: expected integer, got string`), output);
});

test('a response type flip fails the child even after the app handles fetch rejection', () => {
  const { status, output } = runChild('response');
  assert.equal(status, 1, output);
  assert.match(output, /^not ok \d+ - payload under test$/m);
  assert.ok(output.includes(`Family payload response ${adjustment}: body.points: expected integer, got string`), output);
});

test('reinstalling leaves the fault with its owning test, not the next test', () => {
  const { status, output } = runChild('reinstall');
  assert.equal(status, 1, output);
  assert.match(output, /^not ok \d+ - payload under test$/m);
  assert.ok(output.includes(`Family payload request ${adjustment}: body.points: expected integer, got string`), output);
  assert.match(output, /^ok \d+ - next test is clean$/m);
});

test('the default harness serves the same mismatched data without validating it', () => {
  const { status, output } = runChild('legacy');
  assert.equal(status, 0, output);
  assert.match(output, /^ok \d+ - payload under test$/m);
});
