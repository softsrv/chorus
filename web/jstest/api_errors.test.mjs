import { test } from 'node:test';
import assert from 'node:assert/strict';
import { api, ApiError, clearTokens, publicApi, refresh, session, setLogger, setTokens } from '../static/js/api.js';
import { installBrowser, unavailableStorage } from './harness.mjs';
import { installTypedFetch } from './typed-fetch.mjs';
import { time } from './fixtures/dev-wire.mjs';

test('blocked session storage keeps the in-memory session usable and logs only the failed operation', async (t) => {
  installBrowser();
  globalThis.sessionStorage = unavailableStorage('private storage exception text');
  const logs = [];
  setLogger((entry) => logs.push(entry));
  const user = { id: 'u1', email: 'person@example.test', display_name: 'Pat', email_verified: true, has_password: true, created_at: time };
  const calls = installTypedFetch(t, { 'GET /me': () => [200, user] });

  setTokens({ user, access_token: 'fixture-access', refresh_token: 'fixture-refresh' });
  assert.equal(session.user, user);
  assert.deepEqual(await api('GET', '/me'), user);
  assert.equal(calls[0].headers.Authorization, 'Bearer fixture-access');

  clearTokens();
  assert.equal(session.user, null);
  await api('GET', '/me');
  assert.equal(calls[1].headers.Authorization, undefined);
  assert.equal(await refresh(), false);
  assert.equal(calls.length, 2, 'an unreadable refresh token must not start a refresh request');
  assert.deepEqual(logs.filter((entry) => entry.diagnostic), [
    { diagnostic: 'session-storage-write-failed', status: undefined },
    { diagnostic: 'session-storage-remove-failed', status: undefined },
    { diagnostic: 'session-storage-read-failed', status: undefined },
  ]);
  assert.doesNotMatch(JSON.stringify(logs), /private storage exception text|fixture-access|fixture-refresh/);
});

test('undecodable responses keep the null or HTTP error fallback and log only the decode failure and status', async () => {
  const logs = [];
  setLogger((entry) => logs.push(entry));
  let status = 200;
  let reads = 0;
  globalThis.fetch = async () => ({
    status,
    ok: status >= 200 && status < 300,
    json: async () => {
      reads++;
      throw new SyntaxError('private undecodable response');
    },
  });
  const body = { password: 'fixture-password' };

  assert.equal(await publicApi('POST', '/fixture', body), null);
  status = 502;
  await assert.rejects(publicApi('POST', '/fixture', body), (err) => (
    err instanceof ApiError && err.status === 502 && err.message === 'HTTP 502' && err.code === undefined
  ));
  assert.deepEqual(logs, [
    { diagnostic: 'response-json-decode-failed', status: 200 },
    { diagnostic: 'response-json-decode-failed', status: 502 },
  ]);

  status = 204;
  assert.equal(await publicApi('GET', '/fixture'), null);
  assert.equal(reads, 2, 'a 204 never attempts decoding');
  assert.equal(logs.length, 3);
  assert.equal(logs[2].diagnostic, undefined);
  assert.equal(logs[2].status, 204);
});
