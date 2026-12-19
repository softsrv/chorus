import { test } from 'node:test';
import assert from 'node:assert/strict';
import { ROUTES, memberRoute, grownupsRoute, route } from '../app/js/nav.js';

test('ROUTES gives the hashes the app always used', () => {
  assert.deepEqual({ ...ROUTES }, {
    landing: '#/',
    signin: '#/signin',
    signup: '#/signup',
    forgot: '#/forgot',
    verify: '#/verify',
    reset: '#/reset',
    home: '#/home',
    grownups: '#/grownups',
  });
});

test('memberRoute encodes the id and route() decodes it back', () => {
  assert.equal(memberRoute('abc-123'), '#/m/abc-123');
  for (const id of ['01a23316-c78f', 'a b/c?d#e', 'ünï']) {
    const hash = memberRoute(id);
    assert.equal(hash, '#/m/' + encodeURIComponent(id));
    globalThis.location = { hash };
    assert.deepEqual(route(), { name: 'm', args: [id] });
  }
});

test('grownupsRoute gives the bare route or one tab', () => {
  assert.equal(grownupsRoute(), '#/grownups');
  assert.equal(grownupsRoute(''), '#/grownups');
  for (const tab of ['approvals', 'family', 'quests', 'rewards', 'tools', 'settings']) {
    assert.equal(grownupsRoute(tab), '#/grownups/' + tab);
    globalThis.location = { hash: grownupsRoute(tab) };
    assert.deepEqual(route(), { name: 'grownups', args: [tab] });
  }
});

test('grownupsMemberRoute is a kid under the Family tab, and route() reads it back', async () => {
  const { grownupsMemberRoute } = await import('../app/js/nav.js');
  assert.equal(grownupsMemberRoute('m-1'), '#/grownups/family/m-1');
  for (const id of ['01a23316-c78f', 'a b/c?d#e']) {
    globalThis.location = { hash: grownupsMemberRoute(id) };
    assert.deepEqual(route(), { name: 'grownups', args: ['family', id] });
  }
});
