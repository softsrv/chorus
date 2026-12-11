import { test } from 'node:test';
import assert from 'node:assert/strict';
import { buttons, click, installFetch, settle, submit, walk } from './harness.mjs';
import { clearTokens } from '../app/js/api.js';
import { LIMITS } from '../app/js/contract.gen.js';
import { addDays } from '../app/js/util.js';
import { bootFamilyApp, FAMILY_HOUSEHOLD, FAMILY_MEMBER, familyRoutes, field, installFamilyBrowser } from './family-app-boot.mjs';

const hp = '/households/h-1';

test('signup uses the served minimum and Go ceiling in UTF-8 bytes', async () => {
  const { $app } = installFamilyBrowser();
  const calls = installFetch({
    'GET /auth/config': () => [200, { password_min_length: 13 }],
    'POST /auth/register': () => [202, {}],
  });
  await bootFamilyApp('#/signup', { signedIn: false });
  field($app, 'Your name').querySelector('input').value = 'Pat';
  field($app, 'Email').querySelector('input').value = 'pat@example.test';
  const password = field($app, 'Password');
  const input = password.querySelector('input');
  const posts = () => calls.filter(({ method }) => method === 'POST');
  assert.match(password.textContent, /At least 13 bytes/);
  const max = LIMITS.MAX_PASSWORD_BYTES;
  for (const [value, error] of [['é'.repeat(6), 'Use at least 13 bytes.'], [`é${'a'.repeat(max - 1)}`, `Use at most ${max} bytes.`]]) {
    input.value = value;
    await submit(password.parentNode);
    assert.equal(password.querySelector('.field-error').textContent, error);
    assert.deepEqual(posts(), []);
  }
  const exact = ` é${'a'.repeat(max - 4)} `;
  input.value = exact;
  await submit(password.parentNode);
  assert.deepEqual(posts().map(({ path, body }) => [path, body.password]), [['/auth/register', exact]]);
});

test('sign-in accepts a short nonempty password but not one byte over the ceiling', async () => {
  const { $app } = installFamilyBrowser();
  const calls = installFetch({ 'POST /auth/login': () => [401, { error: { code: 'invalid_credentials' } }] });
  await bootFamilyApp('#/signin', { signedIn: false });
  field($app, 'Email').querySelector('input').value = 'pat@example.test';
  const password = field($app, 'Password');
  const input = password.querySelector('input');
  const max = LIMITS.MAX_PASSWORD_BYTES;
  input.value = `é${'a'.repeat(max - 1)}`;
  await submit(password.parentNode);
  assert.equal(password.querySelector('.field-error').textContent, `Use at most ${max} bytes.`);
  assert.deepEqual(calls, []);
  input.value = 'a';
  await submit(password.parentNode);
  assert.deepEqual(calls.map(({ path, body }) => [path, body.password]), [['/auth/login', 'a']]);
});

test('signup stays usable during a stalled config body and ignores it after the deadline', async () => {
  const { $app } = installFamilyBrowser();
  const calls = installFetch({ 'POST /auth/register': () => [202, {}] });
  const fetch = globalThis.fetch;
  let expire, release, signal;
  globalThis.setTimeout = (fn, ms) => { if (ms === 3000) expire = fn; };
  globalThis.fetch = (url, options) => {
    if (!url.endsWith('/auth/config')) return fetch(url, options);
    signal = options.signal;
    return Promise.resolve({ status: 200, ok: true, json: () => new Promise((resolve) => { release = resolve; }) });
  };
  await bootFamilyApp('#/signup', { signedIn: false });
  const password = field($app, 'Password');
  const input = password.querySelector('input');
  assert.match(password.textContent, /server checks the minimum/i);
  field($app, 'Your name').querySelector('input').value = 'Pat';
  field($app, 'Email').querySelector('input').value = 'pat@example.test';
  input.value = 'a'.repeat(LIMITS.MAX_PASSWORD_BYTES + 1);
  await submit(password.parentNode);
  assert.match(password.textContent, /Use at most/);
  assert.deepEqual(calls, []);
  input.value = 'typed';
  expire();
  assert.equal(signal.aborted, true);
  await settle();
  release({ password_min_length: 13 });
  await settle();
  assert.equal(input.value, 'typed');
  assert.match(password.textContent, /server checks the minimum/i);
  await submit(password.parentNode);
  assert.deepEqual(calls.map(({ path, body }) => [path, body.password]), [['/auth/register', 'typed']]);
});

const cases = [
  { title: 'member add', hash: '#/grownups/family', label: 'Name', max: 50, method: 'POST', path: `${hp}/family-members`, key: 'name', missing: 'Please add a name.', open: (app) => click([...app.querySelectorAll('button')].find((b) => b.textContent.endsWith('Add a kid'))) },
  { title: 'member rename', hash: '#/grownups/family', label: 'Name', max: 50, method: 'PUT', path: `${hp}/family-members/m-1`, key: 'name', missing: 'Please add a name.', open: (app) => click(buttons(app, 'Edit')[0]) },
  { title: 'signup', hash: '#/signup', label: 'Your name', max: 50, method: 'POST', path: '/auth/register', key: 'display_name', missing: 'Please add your name.' },
  { title: 'household save', hash: '#/grownups/settings', label: 'Household name', max: 100, method: 'PUT', path: hp, key: 'name', missing: 'Please add a household name.' },
];

for (const c of cases) {
  for (const [alphabet, char] of [['ASCII', 'A'], ['supplementary', '😀']]) {
    test(`${c.title}: ${alphabet} names are limited by trimmed runes`, async () => {
      const { $app } = installFamilyBrowser();
      clearTokens();
      const calls = installFetch({
        ...familyRoutes(),
        [`POST ${hp}/family-members`]: ({ body }) => [201, { ...FAMILY_MEMBER, id: 'm-new', ...body }],
        [`PUT ${hp}/family-members/m-1`]: ({ body }) => [200, { ...FAMILY_MEMBER, ...body }],
        'POST /auth/register': () => [202, { message: 'Check your email to verify your address, then sign in.' }],
        [`PUT ${hp}`]: ({ body }) => [200, { ...FAMILY_HOUSEHOLD, ...body }],
      });
      const signup = c.hash === '#/signup';
      await bootFamilyApp(c.hash, { signedIn: !signup });
      if (c.open) await c.open($app);
      if (signup) {
        field($app, 'Email').querySelector('input').value = 'pat@example.test';
        field($app, 'Password').querySelector('input').value = 'test password';
      }
      const wrap = field(c.open ? document.body : $app, c.label);
      const form = wrap.parentNode;
      assert.equal(form.tagName, 'FORM');
      const name = wrap.querySelector('input');
      const error = wrap.querySelector('.field-error');
      assert.equal(name.maxLength, undefined, 'no native UTF-16 limit');
      assert.equal(name.getAttribute('maxlength'), null);
      const writes = () => calls.filter((req) => req.method !== 'GET' && req.path !== '/auth/refresh');
      for (const [value, message] of [[' \u0085\u00a0 ', c.missing], [char.repeat(c.max + 1), `Use at most ${c.max} characters.`]]) {
        name.value = value;
        await submit(form);
        assert.equal(error.textContent, message);
        assert.equal(name.getAttribute('aria-invalid'), 'true');
        assert.deepEqual(writes(), []);
      }
      const atLimit = char.repeat(c.max);
      name.value = ` \u0085${atLimit}\u00a0 `;
      await submit(form);
      assert.deepEqual(writes().map((req) => [req.method, req.path, req.body[c.key]]), [[c.method, c.path, atLimit]]);
      assert.equal(error.textContent, '');
      assert.equal(name.getAttribute('aria-invalid'), null);
    });
  }
}

for (const [action, sign] of [['Give stars', 1], ['Take stars', -1]]) {
  test(`${action}: accepts the adjustment cap but blocks larger amounts inline`, async () => {
    const { $app } = installFamilyBrowser();
    clearTokens();
    const path = `${hp}/family-members/m-1/points-adjustments`;
    const calls = installFetch({ ...familyRoutes(), [`POST ${path}`]: () => [200, FAMILY_MEMBER] });
    await bootFamilyApp('#/grownups/family');
    await click(buttons($app, 'Stars ±')[0]);
    const wrap = field(document.body, 'How many stars?');
    const amount = wrap.querySelector('input');
    const error = wrap.querySelector('.field-error');
    const button = buttons(document.body, action)[0];
    const max = LIMITS.MAX_ADJUST_POINTS_MAGNITUDE;
    const writes = () => calls.filter((req) => req.method !== 'GET' && req.path !== '/auth/refresh');
    assert.equal(amount.min, LIMITS.MIN_ADJUST_POINTS_MAGNITUDE);
    assert.equal(amount.max, max);

    amount.value = String(max + 1);
    await click(button);
    assert.equal(error.textContent, `Use at most ${max} stars.`);
    assert.equal(amount.getAttribute('aria-invalid'), 'true');
    assert.deepEqual(writes(), []);

    amount.value = String(max);
    await click(button);
    assert.deepEqual(writes().map((req) => [req.path, req.body]), [[path, { points: sign * max, reason: '' }]]);
    assert.equal(error.textContent, '');
  });
}

test('vacation enforces the Go lead time and inclusive trip length', async () => {
  const { $app } = installFamilyBrowser();
  clearTokens();
  const path = `${hp}/vacations`;
  const calls = installFetch({
    ...familyRoutes(),
    [`GET ${path}`]: () => [200, { items: [] }],
    [`POST ${path}`]: ({ body }) => [201, { ...body, id: 'v-1' }],
  });
  await bootFamilyApp('#/grownups/family');
  await click(walk($app).find((node) => node.tagName === 'BUTTON' && node.textContent.endsWith('Plan a vacation')));
  const start = field(document.body, 'First day away');
  const end = field(document.body, 'Last day away');
  const startIn = start.querySelector('input');
  const endIn = end.querySelector('input');
  const form = document.body.querySelector('dialog').querySelector('form');
  const today = startIn.value;
  const lead = LIMITS.MAX_VACATION_LEAD_DAYS;
  const days = LIMITS.MAX_VACATION_DAYS;
  const writes = () => calls.filter((req) => req.method === 'POST' && req.path !== '/auth/refresh');
  assert.equal(startIn.max, addDays(today, lead));
  assert.equal(endIn.max, addDays(today, days - 1));

  endIn.value = startIn.value = addDays(today, lead + 1);
  await submit(form);
  assert.equal(start.querySelector('.field-error').textContent, `Pick a day within the next ${lead} days.`);
  assert.deepEqual(writes(), []);

  startIn.value = addDays(today, lead);
  endIn.value = addDays(startIn.value, days);
  await submit(form);
  assert.equal(end.querySelector('.field-error').textContent, `A vacation can be up to ${days} days.`);
  assert.deepEqual(writes(), []);

  endIn.value = addDays(startIn.value, days - 1);
  await submit(form);
  assert.deepEqual(writes().map((req) => [req.path, req.body]), [[path, {
    start_date: startIn.value, end_date: endIn.value, member_ids: [FAMILY_MEMBER.id],
  }]]);
});
