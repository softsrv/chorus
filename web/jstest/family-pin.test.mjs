import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle, walk, buttons, click, submit } from './harness.mjs';
import { installTypedFetch } from './typed-fetch.mjs';
import { member } from './fixtures/dev-wire.mjs';
import { H, HP, setupFamily } from './family-test-setup.mjs';
import { LIMITS } from '../static/js/contract.gen.js';

let env;
let srv;
let routes;
let openFamily;
beforeEach((t) => {
  ({ env, srv, routes, openFamily } = setupFamily(t));
});

test('dev PIN forms use the generated digit count and keep member creation optional', async (t) => {
  const path = `${HP}/family-members/${srv.members[0].id}/pin`;
  const calls = installTypedFetch(t, {
    ...routes(),
    [`PUT ${path}`]: () => [200, member({ ...srv.members[0], has_pin: true })],
    [`POST ${HP}/family-members`]: ({ body }) => [201, member({ name: body.name, household_id: H, id: 'm-new', has_pin: Boolean(body.pin), points: 0 })],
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
