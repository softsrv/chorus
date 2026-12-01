import { test } from 'node:test';
import assert from 'node:assert/strict';
import { ApiError, publicApi } from '../static/js/api.js';
import { logClientError } from '../static/js/dom.js';
import { captureConsoleErrors, installFetch } from './harness.mjs';

const operation = 'fixture_request';
const privateText = 'synthetic private fixture text';
const fallback = (cause) => [{ operation, cause }];
const http = (code_present) => [{ operation, cause: 'http', status: 422, code_present }];

test('HTTP failures retain numeric status and only the presence of a nonblank code', async (t) => {
  const records = captureConsoleErrors(t);
  const originalFetch = globalThis.fetch;
  t.after(() => { globalThis.fetch = originalFetch; });
  const codes = [undefined, 'Bearer synthetic fixture credential', null, '', ' \t', 42];
  for (const code of codes) {
    installFetch({ 'GET /fixture': () => [422, { error: { code, message: privateText, fields: { input: privateText } } }] });
    await assert.rejects(publicApi('GET', '/fixture'), (err) => {
      assert.ok(err instanceof ApiError);
      logClientError(operation, err);
      return true;
    });
  }
  assert.deepEqual(records, [http(false), http(true), http(false), http(false), http(false), http(false)]);
});

test('a rejected fetch keeps the existing network ApiError and reports only the network marker', async (t) => {
  const records = captureConsoleErrors(t);
  const originalFetch = globalThis.fetch;
  t.after(() => { globalThis.fetch = originalFetch; });
  globalThis.fetch = async () => { throw new TypeError(privateText); };
  await assert.rejects(publicApi('GET', '/fixture'), (err) => {
    assert.ok(err instanceof ApiError);
    assert.equal(err.status, 0);
    assert.equal(err.message, 'Network error — is the server running?');
    logClientError(operation, err);
    return true;
  });
  assert.deepEqual(records, [fallback('network')]);
});

test('exception and invalid-status diagnostics have only a fixed cause label', (t) => {
  const records = captureConsoleErrors(t);
  const unknown = Object.assign(new Error(privateText), { name: privateText, stack: privateText, payload: privateText });
  const malformed = Object.assign(new Error(privateText), { name: { value: privateText } });
  for (const err of [new TypeError(privateText), new SyntaxError(privateText), new Error(privateText), unknown, malformed,
    privateText, { name: 'TypeError', payload: privateText }, ...[99, 600, 400.5, '422'].map((status) => new ApiError(status, {}))]) {
    logClientError(operation, err);
  }
  assert.deepEqual(records, [fallback('TypeError'), fallback('SyntaxError'), ...Array.from({ length: 9 }, () => fallback('Error'))]);
});
