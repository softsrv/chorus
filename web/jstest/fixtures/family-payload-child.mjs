import assert from 'node:assert/strict';
import { beforeEach, test } from 'node:test';
import { publicApi } from '../../app/js/api.js';
import { FAMILY_MEMBER, installFamilyFetch } from '../family-app-boot.mjs';
import { installFetch } from '../harness.mjs';

const mode = process.env.FAMILY_PAYLOAD_CASE;
const path = '/households/h-1/family-members/m-1/points-adjustments';
const body = { points: 2, reason: 'Helped tidy up' };
const routes = (reply = FAMILY_MEMBER) => ({ [`POST ${path}`]: () => [200, reply] });
const badBody = { ...body, points: '2' };
const badReply = { ...FAMILY_MEMBER, points: String(FAMILY_MEMBER.points) };
const send = (payload = body) => publicApi('POST', path, payload);

if (mode === 'reinstall') {
  // Flow suites also bind their installer using the beforeEach test context.
  beforeEach((t) => installFamilyFetch(t, routes()));
}

await test('payload under test', async (t) => {
  if (mode === 'legacy') {
    const calls = installFetch(routes(badReply));
    assert.deepEqual(await send(badBody), badReply);
    assert.deepEqual(calls.map((call) => call.body), [badBody]);
    return;
  }
  if (mode !== 'reinstall') installFamilyFetch(t, routes(mode === 'response' ? badReply : FAMILY_MEMBER));
  if (mode === 'request' || mode === 'response' || mode === 'reinstall') {
    const payload = mode === 'response' ? body : badBody;
    // The production caller converts the fetch rejection to an ApiError.
    await assert.rejects(() => send(payload), { status: 0 });
    if (mode === 'reinstall') {
      installFamilyFetch(t, routes());
      assert.deepEqual(await send(), FAMILY_MEMBER);
    }
  } else {
    assert.deepEqual(await send(), FAMILY_MEMBER);
  }
});

if (mode === 'reinstall') {
  await test('next test is clean', async () => {
    assert.deepEqual(await send(), FAMILY_MEMBER);
  });
}
