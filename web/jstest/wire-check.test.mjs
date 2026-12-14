import { test } from 'node:test';
import assert from 'node:assert/strict';
import { publicApi as familyApi } from '../app/js/api.js';
import { publicApi as devApi } from '../static/js/api.js';
import { deliberatelyMalformed, installTypedFetch } from './typed-fetch.mjs';
import { FAMILY, REAL } from './wire-check.mjs';

// Capture the actual teardown callback, rather than draining diagnostics: the
// callback must restore fetch and throw even when the client handled the reply.
function owner() {
  let finish;
  return { after(fn) { finish = fn; }, finish() { finish(); } };
}

const error = { error: { code: 'invalid', message: 'Invalid.', fields: { email: 'Invalid email.' } } };
const config = { google_calendar: false, google_client_id: '', google_sign_in: false, password_min_length: 8 };

for (const [name, api, contract] of [['family', familyApi, FAMILY], ['dev', devApi, REAL]]) {
  const install = (t, routes) => installTypedFetch(t, routes, contract);
  test(`${name}: real requests report bad keys, values and bodyless-route bodies at teardown`, async () => {
    const t = owner();
    install(t, { 'POST /auth/login': () => [401, error], 'GET /auth/config': () => [200, config] });
    await assert.rejects(api('POST', '/auth/login', { email: 'x' })); // omission alone is fine
    await assert.rejects(api('POST', '/auth/login', { emial: 'x', password: 3 }));
    await api('GET', '/auth/config', null);
    assert.throws(() => t.finish(), (err) => {
      assert.match(err.message, /request body\.emial: undeclared key/);
      assert.match(err.message, /request body\.password: expected string/);
      assert.match(err.message, /GET \/auth\/config request body: sent to a route with no request type/);
      assert.equal(err.message.split('\n').length, 4);
      return true;
    });
  });

  test(`${name}: handled error and incomplete success fixtures still fail the owner`, async () => {
    const t = owner();
    const original = globalThis.fetch;
    const badConfig = { ...config };
    delete badConfig.google_client_id;
    let reply = deliberatelyMalformed({ ...badConfig }, 'test exact object exception');
    install(t, {
      'GET /auth/config': () => [200, reply],
      'POST /auth/login': () => [401, { error: { message: 'Invalid.', fields: { email: 5 } } }],
    });
    // The family and vacation suites wrap fetch to defer selected replies.
    // Cleanup must restore the original even if the wrapper is still installed.
    const routedFetch = globalThis.fetch;
    globalThis.fetch = async (...args) => routedFetch(...args);
    await api('GET', '/auth/config');
    reply = badConfig;
    await api('GET', '/auth/config');
    await assert.rejects(api('POST', '/auth/login', {}));
    assert.throws(() => t.finish(), (err) => {
      assert.equal(globalThis.fetch, original);
      assert.match(err.message, /response 200 body\.google_client_id: missing required key/);
      assert.match(err.message, /response 401 body\.error\.code: missing required key/);
      assert.match(err.message, /response 401 body\.error\.fields: expected/);
      assert.equal(err.message.split('\n').length, 4);
      return true;
    });
    const next = owner();
    install(next, { 'GET /auth/config': () => [200, config] });
    assert.deepEqual(await api('GET', '/auth/config'), config);
    next.finish();
    assert.equal(globalThis.fetch, original);
  });
}

const pending = () => new Promise(() => {});
test('typed fetch preserves bodyless success, unmatched 404 and both abort phases', { timeout: 1000 }, async (t) => {
  let handler = pending;
  installTypedFetch(t, {
    'POST /auth/reset-password': () => [204, null],
    'GET /auth/config': () => handler(),
  });
  assert.equal(await devApi('POST', '/auth/reset-password', {}), null);
  const missing = await fetch('/api/v1/me', { method: 'GET' });
  assert.equal(missing.status, 404);
  assert.equal((await missing.json()).error.code, 'not_found');
  const headers = new AbortController();
  const request = fetch('/api/v1/auth/config', { method: 'GET', signal: headers.signal });
  headers.abort();
  await assert.rejects(request, { name: 'AbortError' });
  handler = () => [200, pending()];
  const json = new AbortController();
  const response = await fetch('/api/v1/auth/config', { method: 'GET', signal: json.signal });
  const body = response.json();
  json.abort();
  await assert.rejects(body, { name: 'AbortError' });
});
