import { test } from 'node:test';
import assert from 'node:assert/strict';
import { click, installBrowser, installFetch, loadApp, settle, submit, walk } from './harness.mjs';
import { bootFamilyApp, FAMILY_TOKENS, installFamilyBrowser, installFamilyFetch } from './family-app-boot.mjs';
import { deliberatelyMalformed, installTypedFetch } from './typed-fetch.mjs';
import { clearTokens as clearFamilyTokens } from '../app/js/api.js';
import { clearTokens as clearDevTokens, setTokens } from '../static/js/api.js';
import { LIMITS } from '../app/js/contract.gen.js';

const min = 13;
const max = LIMITS.PASSWORD_MAX_BYTES;
const floor = LIMITS.PASSWORD_MIN_BYTES_FLOOR;
const accountRoutes = {
  'GET /me/sessions': () => [200, { items: [] }],
  'GET /me/google-calendar': () => [200, { status: 'unavailable' }],
};
const configFields = { google_sign_in: false, google_calendar: false, google_client_id: '' };
const config = () => [200, { ...configFields, password_min_bytes: min }];
const install = (t, c, routes) => (c.family ? installFamilyFetch : installTypedFetch)(t, routes);
const selectTab = ($app, label) => click(walk($app).find((n) => n.getAttribute('role') === 'tab' && n.textContent === label));
const cases = [
  { title: 'app signup', family: true, url: '#/signup', path: '/auth/register' },
  { title: 'app reset', family: true, url: '/reset-password?token=reset-test', path: '/auth/reset-password' },
  { title: 'dev register', url: '/dev/', tab: 'Register', path: '/auth/register' },
  { title: 'dev reset', url: '/dev/reset-password', path: '/auth/reset-password' },
  { title: 'dev change', url: '/dev/account', path: '/me/password', key: 'new_password' },
];

const realSetTimeout = globalThis.setTimeout;

function browser(c) {
  globalThis.setTimeout = realSetTimeout;
  const { $app } = c.family ? installFamilyBrowser() : installBrowser();
  if (c.family) clearFamilyTokens();
  else {
    clearDevTokens();
    location.pathname = c.url;
    location.search = c.url === '/dev/reset-password' ? '?token=reset-test' : '';
    history.replaceState = (_state, _title, url) => {
      const { pathname, search } = new URL(url, 'http://chorus.test');
      Object.assign(location, { pathname, search });
    };
    if (c.key) setTokens(FAMILY_TOKENS);
  }
  return $app;
}

async function open(c, $app) {
  if (c.family) await bootFamilyApp(c.url, { signedIn: false });
  else {
    await loadApp();
    if (c.tab) await selectTab($app, c.tab);
  }
}

function formFor($app, key) {
  const input = walk($app).find((n) => n.tagName === 'INPUT' && n.name === key);
  assert.ok(input, `missing ${key} input`);
  let form = input.parentNode;
  while (form.tagName !== 'FORM') form = form.parentNode;
  for (const n of walk(form).filter((n) => n.tagName === 'INPUT')) {
    if (n.name === 'email') n.value = 'pat@example.test';
    if (n.name === 'display_name') n.value = 'Pat';
    if (n.name === 'current_password') n.value = ' old ';
  }
  return { input, form };
}

function assertUnconstrained(input) {
  for (const attr of ['minlength', 'maxlength', 'pattern']) assert.equal(input.getAttribute(attr), null);
  assert.equal(input.minLength, undefined);
  assert.equal(input.maxLength, undefined);
  assert.equal(input.pattern, undefined);
}

for (const c of cases) {
  for (const [boundary, accepted] of [['minimum', ` ${'é'.repeat((min - 1) / 2)}`], ['maximum', '😀'.repeat(max / 4)]]) {
    test(`${c.title}: applies inclusive UTF-8 bounds and sends the ${boundary} unchanged`, async (t) => {
      const $app = browser(c);
      const key = c.key ?? 'password';
      const calls = install(t, c, { ...accountRoutes, 'GET /auth/config': config,
        [`POST ${c.path}`]: () => c.path === '/auth/register' ? [202, { message: 'Check your email.' }] : [204, null],
      });
      await open(c, $app);
      assert.match($app.textContent, new RegExp(`Minimum: ${min} bytes\\. Maximum: ${max} bytes\\.`));
      const { input, form } = formFor($app, key);
      assert.equal(input.minLength, undefined);
      assert.equal(input.maxLength, undefined);
      assert.equal(input.getAttribute('minlength'), null);
      assert.equal(input.getAttribute('maxlength'), null);
      const writes = () => calls.filter((req) => req.method === 'POST' && req.path === c.path);
      for (const [password, error] of [['é'.repeat(6), `Use at least ${min} bytes.`], [`${'😀'.repeat(max / 4)}a`, `Use at most ${max} bytes.`]]) {
        input.value = password;
        await submit(form);
        assert.match(input.parentNode.textContent, new RegExp(error));
        assert.equal(writes().length, 0);
      }
      input.value = accepted;
      await submit(form);
      assert.deepEqual(writes().map((req) => req.body[key]), [accepted]);
      if (c.key) {
        const current = walk(form).find((n) => n.name === 'current_password');
        assertUnconstrained(current);
        assert.equal(writes()[0].body.current_password, ' old ');
      }
      if (c.path === '/auth/reset-password') assert.equal(writes()[0].body.token, 'reset-test');
    });
  }
}

const fallbackGuide = `Default minimum: ${floor} bytes (this server may require more). Maximum: ${max} bytes.`;
const pending = () => new Promise(() => {});

for (const c of cases) {
  for (const [failure, badConfig] of [
    ['failed request', () => [503, { error: { code: 'unavailable', message: 'Service unavailable.' } }]],
    ['missing minimum', () => [200, deliberatelyMalformed({ ...configFields }, 'exercise fallback when the minimum is missing')]],
    ['invalid minimum', () => [200, deliberatelyMalformed({ ...configFields, password_min_bytes: String(min) }, 'exercise fallback when the minimum is not an integer')]],
    ['stalled headers', pending],
    ['stalled JSON', () => [200, pending()]],
  ]) {
    test(`${c.title}: ${failure} leaves a usable explicit default, and revisiting retries`, async (t) => {
      const $app = browser(c);
      const timers = new Map();
      const oldClearTimeout = globalThis.clearTimeout;
      globalThis.setTimeout = (fire) => {
        const id = Symbol();
        timers.set(id, fire);
        return id;
      };
      globalThis.clearTimeout = (id) => { timers.delete(id); };
      t.after(() => {
        globalThis.setTimeout = realSetTimeout;
        globalThis.clearTimeout = oldClearTimeout;
      });
      let recovered = false;
      let signal;
      const calls = install(t, c, { ...accountRoutes,
        'GET /auth/config': (req) => { signal = req.signal; return recovered ? config() : badConfig(); },
        [`POST ${c.path}`]: () => [422, { error: { code: 'invalid_input', message: 'Invalid input.', fields: { [c.key ?? 'password']: 'Server-side field error.' } } }],
      });
      await open(c, $app);
      const key = c.key ?? 'password';
      const { input, form } = formFor($app, key);
      const button = walk(form).find((n) => n.tagName === 'BUTTON');
      const atFloor = 'x'.repeat(floor);
      input.value = atFloor;
      const submission = submit(form);
      if (failure.startsWith('stalled')) {
        await settle();
        assert.equal(button.disabled, true);
        assert.equal(timers.size, 1);
        assert.ok(!calls.some((req) => req.method === 'POST'));
        timers.values().next().value();
        assert.equal(signal?.aborted, true);
      }
      await submission;
      assert.equal(timers.size, 0);
      assert.ok($app.textContent.includes(fallbackGuide));
      assert.match(input.parentNode.textContent, /Server-side field error\./i);
      assert.equal(button.disabled, false);
      assert.deepEqual(calls.filter((req) => req.method === 'POST').map((req) => req.body[key]), [atFloor]);

      recovered = true;
      if (c.tab) {
        await selectTab($app, 'Forgot password');
        await selectTab($app, c.tab);
      } else if (c.key) {
        await click(walk(document.getElementById('nav-actions')).find((n) => n.textContent === 'Account'));
      } else if (!c.family) {
        // A dev email link is a fresh page visit.
        await open(c, $app);
      } else if (c.url === '#/signup') {
        location.hash = '#/signin';
        window.dispatchEvent(new Event('hashchange'));
        await settle();
        location.hash = c.url;
        window.dispatchEvent(new Event('hashchange'));
      } else {
        // An app reset token is consumed on view entry. Reopen the email link.
        await open(c, $app);
      }
      await settle();
      assert.ok($app.textContent.includes(`Minimum: ${min} bytes. Maximum: ${max} bytes.`));
      assert.ok(!$app.textContent.includes(fallbackGuide));
    });
  }
}

test('dev registration config and pending submit cannot replace or post from a view left behind', async () => {
  const c = cases.find((entry) => entry.tab);
  const $app = browser(c);
  let release;
  const response = new Promise((resolve) => { release = resolve; });
  const calls = installFetch({ 'GET /auth/config': () => response });
  await open(c, $app);
  const { input, form } = formFor($app, 'password');
  input.value = 'x'.repeat(min);
  const submission = submit(form);
  await selectTab($app, 'Forgot password');
  const current = $app.children[0];
  release(config());
  await submission;
  assert.equal($app.children[0], current);
  assert.match($app.textContent, /Send reset link/);
  assert.ok(!$app.textContent.includes(`Minimum: ${min} bytes`));
  assert.deepEqual(calls.map((req) => [req.method, req.path]), [['GET', '/auth/config']], 'login and register shared one read');
});

test('app signup config and pending submit cannot affect sign-in after navigation', async () => {
  const c = cases.find((entry) => entry.url === '#/signup');
  const $app = browser(c);
  let release;
  const response = new Promise((resolve) => { release = resolve; });
  const calls = installFetch({ 'GET /auth/config': () => response });
  await open(c, $app);
  const { input, form } = formFor($app, 'password');
  input.value = 'x'.repeat(min);
  const submission = submit(form);
  location.hash = '#/signin';
  window.dispatchEvent(new Event('hashchange'));
  await settle();
  const current = $app.children[0];
  release(config());
  await submission;
  assert.equal($app.children[0], current);
  assert.match($app.textContent, /Welcome back!/);
  assert.ok(!$app.textContent.includes(`Minimum: ${min} bytes`));
  assert.deepEqual(calls.map((req) => [req.method, req.path]), [['GET', '/auth/config']]);
});

for (const c of [{ title: 'app', family: true, url: '#/signin' }, { title: 'dev', url: '/dev/' }]) {
  test(`${c.title}: sign-in sends existing credentials unchanged without a new-password limit`, async () => {
    const $app = browser(c);
    const calls = installFetch({ 'GET /auth/config': config,
      'POST /auth/login': () => [401, { error: { code: 'invalid_credentials', message: 'Invalid credentials.' } }],
    });
    await open(c, $app);
    const { input, form } = formFor($app, 'password');
    assertUnconstrained(input);
    assert.doesNotMatch($app.textContent, /minimum|maximum/i);
    const existingPasswords = [' old ', 'x'.repeat(max + 1)];
    for (const value of existingPasswords) {
      input.value = value;
      await submit(form);
    }
    assert.deepEqual(calls.filter((req) => req.path === '/auth/login').map((req) => req.body.password), existingPasswords);
  });
}

test('dev delete account sends a shorter existing password unchanged', async () => {
  const c = cases.find((entry) => entry.key);
  const $app = browser(c);
  const calls = installFetch({ ...accountRoutes, 'GET /auth/config': config, 'DELETE /me': () => [204, null] });
  await open(c, $app);
  const { input, form } = formFor($app, 'password');
  assertUnconstrained(input);
  input.value = ' old ';
  await submit(form);
  assert.deepEqual(calls.filter((req) => req.method === 'DELETE' && req.path === '/me').map((req) => req.body), [{ password: ' old ' }]);
});

for (const c of cases) {
  test(`${c.title}: does not clamp a server minimum above the maximum`, async () => {
    const $app = browser(c);
    const calls = installFetch({ ...accountRoutes, 'GET /auth/config': () => [200, { password_min_bytes: max + 1 }] });
    await open(c, $app);
    assert.ok($app.textContent.includes(`Minimum: ${max + 1} bytes. Maximum: ${max} bytes.`));
    const { input, form } = formFor($app, c.key ?? 'password');
    input.value = 'a'.repeat(max);
    await submit(form);
    assert.match(input.parentNode.textContent, /No password can meet both limits/);
    assert.ok(!calls.some((req) => req.method === 'POST'));
  });
}
