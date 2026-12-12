// The family app handles the links QuestParty emails: /verify-email?token=… and
// /reset-password?token=… open the app (served at the site root), which takes
// the token out of the address bar and spends it at the API.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { settle, submit, walk } from './harness.mjs';
import { LIMITS } from '../app/js/contract.gen.js';
import { go, ROUTES } from '../app/js/nav.js';
import { bootFamilyApp, FAMILY_HOUSEHOLD, FAMILY_TOKENS, installFamilyBrowser, installFamilyFetch, REFRESH_KEY } from './family-app-boot.mjs';

let $app;
let replaced;
let installFetch;

beforeEach((t) => {
  ({ $app, replaced } = installFamilyBrowser());
  installFetch = (routes) => installFamilyFetch(t, routes);
});

const AUTH_CONFIG = { google_sign_in: false, google_calendar: false, google_client_id: '', password_min_length: 13 };

// An emailed link opens the app signed out, at a real path.
const openLink = (url) => bootFamilyApp(url, { signedIn: false });

const text = () => $app.textContent;
const form = () => walk($app).find((n) => n.tagName === 'FORM');
const passwordInput = () => walk($app).find((n) => n.tagName === 'INPUT' && n.name === 'password');

test('a verify link spends its token, signs in and goes home, and the token leaves the URL', async () => {
  const calls = installFetch({
    'POST /auth/verify-email': () => [200, FAMILY_TOKENS],
    'GET /households': () => [200, { items: [FAMILY_HOUSEHOLD] }],
    'GET /households/h-1/family-members': () => [200, { items: [] }],
  });
  await openLink('/verify-email?token=tok-v');

  assert.deepEqual(replaced, ['/#/verify'], 'the URL becomes the hash route, without the token');
  const posted = calls.filter((c) => c.method === 'POST' && c.path === '/auth/verify-email');
  assert.equal(posted.length, 1);
  assert.equal(posted[0].body.token, 'tok-v');
  assert.equal(localStorage.getItem(REFRESH_KEY), 'fake-refresh', 'signed in on this device');
  assert.equal(location.hash, '#/home');
});

test('a used or expired verify link explains itself and offers sign in', async () => {
  installFetch({ 'POST /auth/verify-email': () => [400, { error: { code: 'invalid_token', message: 'Invalid or expired token.' } }] });
  await openLink('/verify-email?token=old');

  assert.match(text(), /That link didn’t work/);
  assert.ok(walk($app).some((n) => n.tagName === 'A' && n.href === '#/signin'), 'links to sign in');
  assert.equal(localStorage.getItem(REFRESH_KEY), null);
});

test('a reset link sets the new password, signs this device out and goes to sign in', async () => {
  localStorage.setItem(REFRESH_KEY, 'stale-refresh');
  const calls = installFetch({ 'POST /auth/reset-password': () => [204, null] });
  await openLink('/reset-password?token=tok-r');

  assert.deepEqual(replaced, ['/#/reset']);
  assert.match(text(), /Choose a new password/);
  passwordInput().value = 'a-new-password';
  await submit(form());

  const posted = calls.filter((c) => c.method === 'POST' && c.path === '/auth/reset-password');
  assert.deepEqual(posted.map((c) => c.body), [{ token: 'tok-r', password: 'a-new-password' }]);
  assert.equal(localStorage.getItem(REFRESH_KEY), null, 'the device forgot its revoked session');
  assert.equal(location.hash, '#/signin');
});

test('a reset with a too-short password shows the field error and keeps the form', async () => {
  installFetch({ 'POST /auth/reset-password': () => [422, { error: { code: 'validation_failed', message: 'Invalid input.', fields: { password: 'must be at least 8 bytes' } } }] });
  await openLink('/reset-password?token=tok-r');
  passwordInput().value = 'short';
  await submit(form());

  assert.match(text(), /Must be at least 8 bytes\./);
  assert.ok(form(), 'the form stays up');
});

test('reset applies configured byte bounds without altering the submitted password', async () => {
  const calls = installFetch({
    'GET /auth/config': () => [200, AUTH_CONFIG],
    'POST /auth/reset-password': () => [204, null],
  });
  await openLink('/reset-password?token=tok-r');
  assert.match(text(), /At least 13 bytes/);
  const max = LIMITS.MAX_PASSWORD_BYTES;
  for (const [value, error] of [['é'.repeat(6), /Use at least 13 bytes/], [`é${'a'.repeat(max - 1)}`, /Use at most \d+ bytes/]]) {
    passwordInput().value = value;
    await submit(form());
    assert.match(text(), error);
    assert.equal(calls.some(({ method }) => method === 'POST'), false);
  }
  const exact = ` ${'é'.repeat(5)}a `;
  passwordInput().value = exact;
  await submit(form());
  assert.deepEqual(calls.filter(({ method }) => method === 'POST').map(({ body }) => body), [{ token: 'tok-r', password: exact }]);
});

test('pending reset configuration cannot replace a newer view', async () => {
  const calls = installFetch({ 'POST /auth/reset-password': () => [422, { error: { code: 'validation_failed', message: 'Invalid input.', fields: { password: 'minimum checked by server' } } }] });
  const fetch = globalThis.fetch;
  let release;
  globalThis.fetch = (url, options) => url.endsWith('/auth/config')
    ? new Promise((resolve) => { release = resolve; }) : fetch(url, options);
  await openLink('/reset-password?token=tok-r');
  assert.match(text(), /server checks the minimum/i);
  passwordInput().value = 'short';
  await submit(form());
  assert.ok(calls.some(({ path, body }) => path === '/auth/reset-password' && body.password === 'short'));
  assert.match(text(), /Minimum checked by server\./);
  go(ROUTES.signin);
  window.dispatchEvent(new Event('hashchange'));
  await settle();
  assert.match(text(), /Welcome back!/);
  const current = form();
  passwordInput().value = 'new input';
  release({ status: 200, ok: true, json: async () => AUTH_CONFIG });
  await settle();
  assert.equal(form(), current);
  assert.equal(passwordInput().value, 'new input');
  assert.doesNotMatch(text(), /At least 13 bytes/);
});

test('a refused reset token offers a new link', async () => {
  installFetch({ 'POST /auth/reset-password': () => [400, { error: { code: 'invalid_token', message: 'Invalid or expired token.' } }] });
  await openLink('/reset-password?token=old');
  passwordInput().value = 'a-new-password';
  await submit(form());

  assert.match(text(), /That link didn’t work/);
  assert.ok(walk($app).some((n) => n.tagName === 'A' && n.href === '#/forgot'), 'links to ask for a new one');
});

test('reopening #/reset after the token was taken asks for a new link without calling the API', async () => {
  const calls = installFetch({});
  await openLink('/#/reset');

  assert.match(text(), /That link didn’t work/);
  assert.equal(calls.length, 0);
});

test('the forgot-password link opens the forgot form', async () => {
  installFetch({});
  await openLink('/forgot-password');

  assert.deepEqual(replaced, ['/#/forgot']);
  assert.match(text(), /Forgot your password\?/);
});
