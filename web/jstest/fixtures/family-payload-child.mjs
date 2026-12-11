import assert from 'node:assert/strict';
import { test } from 'node:test';
import { publicApi } from '../../app/js/api.js';
import { FAMILY_MEMBER, installFamilyFetch } from '../family-app-boot.mjs';

const mode = process.env.FAMILY_PAYLOAD_CASE;
const path = '/households/h-1/family-members/m-1/points-adjustments';
const body = { points: 2, reason: 'Helped tidy up' };
const routes = (reply = FAMILY_MEMBER) => ({ [`POST ${path}`]: () => [200, reply] });

await test('payload under test', async (t) => {
  const reply = mode === 'response' ? { ...FAMILY_MEMBER, points: String(FAMILY_MEMBER.points) } : FAMILY_MEMBER;
  installFamilyFetch(t, routes(reply));
  const payload = mode === 'request' ? { ...body, points: '2' } : body;
  const send = () => publicApi('POST', path, payload);
  if (mode === 'request' || mode === 'response') {
    // The production caller converts the fetch rejection to an ApiError.
    await assert.rejects(send, { status: 0 });
  } else {
    assert.deepEqual(await send(), FAMILY_MEMBER);
  }
});
