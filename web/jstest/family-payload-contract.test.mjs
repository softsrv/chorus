import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { checkFamilyRequest } from './family-payload-contract.mjs';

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
