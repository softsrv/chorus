// The family app handles the links Chorus emails: /verify-email?token=… and
// /reset-password?token=… open the app (served at the site root), which takes
// the token out of the address bar and spends it at the API.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { installBrowser, installFetch, settle, submit, walk } from './harness.mjs';

const REFRESH_KEY = 'chorus.app.refresh_token';
const USER = { id: 'u-1', email: 'pat@example.test', display_name: 'Pat', email_verified: true };
const TOKENS = { access_token: 'fake-access', refresh_token: 'fake-refresh', user: USER };

let $app;
let replaced;

beforeEach(() => {
  ({ $app } = installBrowser());
  // The family app's views use a little more DOM than the test client's.
  Element.prototype.focus = () => {};
  Element.prototype.removeAttribute = function removeAttribute(k) { delete this.attributes[k]; };
  // Only tag-name selectors, which is all the views use.
  Element.prototype.querySelector = function querySelector(tag) {
    return walk(this).find((n) => n.tagName === tag.toUpperCase()) || null;
  };
  Object.defineProperty(Element.prototype, 'classList', {
    configurable: true,
    get() {
      const words = () => this.className.split(/\s+/).filter(Boolean);
      return {
        add: (c) => { if (!words().includes(c)) this.className = [...words(), c].join(' '); },
        remove: (c) => { this.className = words().filter((w) => w !== c).join(' '); },
        toggle: (c, on) => { if (on ?? !words().includes(c)) this.classList.add(c); else this.classList.remove(c); },
        contains: (c) => words().includes(c),
      };
    },
  });
  window.scrollTo = () => {};
  globalThis.setTimeout = () => 0; // toasts dismiss themselves on a timer
  replaced = [];
  history.replaceState = (_s, _t, url) => {
    replaced.push(url);
    const u = new URL(url, 'http://chorus.test');
    Object.assign(location, { pathname: u.pathname, search: u.search, hash: u.hash });
  };
});

let importCount = 0;
async function openLink(url) {
  const u = new URL(url, 'http://chorus.test');
  Object.assign(location, { pathname: u.pathname, search: u.search, hash: u.hash });
  importCount += 1;
  await import(`../app/js/app.js?links=${importCount}`);
  await settle();
}

const text = () => $app.textContent;
const form = () => walk($app).find((n) => n.tagName === 'FORM');
const passwordInput = () => walk($app).find((n) => n.tagName === 'INPUT' && n.name === 'password');

test('a verify link spends its token, signs in and goes home, and the token leaves the URL', async () => {
  const calls = installFetch({
    'POST /auth/verify-email': () => [200, TOKENS],
    'GET /households': () => [200, { items: [{ id: 'h-1', name: 'Pat’s family' }] }],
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
  installFetch({ 'POST /auth/reset-password': () => [422, { error: { code: 'validation_failed', message: 'Invalid input.', fields: { password: 'must be at least 8 characters' } } }] });
  await openLink('/reset-password?token=tok-r');
  passwordInput().value = 'short';
  await submit(form());

  assert.match(text(), /Must be at least 8 characters\./);
  assert.ok(form(), 'the form stays up');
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
