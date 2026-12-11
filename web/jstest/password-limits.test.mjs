import { test } from 'node:test';
import assert from 'node:assert/strict';
import { click, installBrowser, installFetch, loadApp, settle, submit, walk } from './harness.mjs';
import { bootFamilyApp, FAMILY_TOKENS, installFamilyBrowser } from './family-app-boot.mjs';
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
const config = () => [200, { password_min_bytes: min, google_sign_in: false, google_calendar: false }];
const selectTab = ($app, label) => click(walk($app).find((n) => n.getAttribute('role') === 'tab' && n.textContent === label));
const cases = [
  { title: 'app signup', family: true, url: '#/signup', path: '/auth/register' },
  { title: 'app reset', family: true, url: '/reset-password?token=reset-test', path: '/auth/reset-password' },
  { title: 'dev register', url: '/dev/', tab: 'Register', path: '/auth/register' },
  { title: 'dev reset', url: '/dev/reset-password', path: '/auth/reset-password' },
  { title: 'dev change', url: '/dev/account', path: '/me/password', key: 'new_password' },
];

function browser(c) {
  const { $app } = c.family ? installFamilyBrowser() : installBrowser();
  if (c.family) clearFamilyTokens();
  else {
    clearDevTokens();
    location.pathname = c.url;
    location.search = '?token=reset-test';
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

for (const c of cases) {
  for (const [boundary, accepted] of [['minimum', ` ${'é'.repeat((min - 1) / 2)}`], ['maximum', '😀'.repeat(max / 4)]]) {
    test(`${c.title}: applies inclusive UTF-8 bounds and sends the ${boundary} unchanged`, async () => {
      const $app = browser(c);
      const key = c.key ?? 'password';
      const calls = installFetch({ ...accountRoutes, 'GET /auth/config': config,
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
      if (c.key) assert.equal(writes()[0].body.current_password, ' old ');
      if (c.path === '/auth/reset-password') assert.equal(writes()[0].body.token, 'reset-test');
    });
  }
}
