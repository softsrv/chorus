// Dev client: member and household PIN form bounds.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { buttons, loadApp, submit, walk } from './harness.mjs';
import { installTypedFetch } from './typed-fetch.mjs';
import { member } from './fixtures/dev-wire.mjs';
import { H, HP, setupFamily } from './family-test-setup.mjs';
import { LIMITS } from '../app/js/contract.gen.js';
import { pinForm } from '../static/js/household.js';

let env;
let routes;
let openFamily;
beforeEach((t) => {
  ({ env, routes, openFamily } = setupFamily(t));
});

test('dev member and household PIN forms use the generated width', async (t) => {
  const { PIN_DIGITS: count } = LIMITS;
  const calls = installTypedFetch(t, {
    ...routes(),
    [`POST ${HP}/family-members`]: ({ body }) => [201, member({ name: body.name, household_id: H, id: 'm-new', has_pin: Boolean(body.pin), points: 0 })],
  });
  await loadApp();
  await openFamily();
  const add = buttons(env.$app, 'Add member')[0].parentNode;
  assert.match(add.textContent, new RegExp(`PIN \\(optional, ${count} digits\\)`));
  const inputNamed = (root, name) => walk(root).find((n) => n.tagName === 'INPUT' && n.name === name);
  const memberPin = inputNamed(add, 'pin');
  inputNamed(add, 'name').value = 'Pat';
  memberPin.value = '7'.repeat(count - 1);
  await submit(add);
  assert.match(add.textContent, new RegExp(`must be exactly ${count} digits`, 'i'));
  const posted = () => calls.filter(({ method, path }) => method === 'POST' && path === `${HP}/family-members`);
  assert.deepEqual(posted(), []);
  memberPin.value = '7'.repeat(count);
  await submit(add);
  assert.deepEqual(posted().map(({ body }) => body.pin), ['7'.repeat(count)]);

  const received = [];
  const household = pinForm({ submit: 'Unlock', onPin: (pin) => received.push(pin) });
  const input = inputNamed(household, 'pin');
  assert.equal(input.getAttribute('placeholder'), `${count} digits`);
  input.value = '7'.repeat(count + 1);
  await submit(household);
  assert.match(household.textContent, new RegExp(`must be exactly ${count} digits`, 'i'));
  assert.deepEqual(received, []);
  input.value = '7'.repeat(count);
  await submit(household);
  assert.deepEqual(received, ['7'.repeat(count)]);
});
