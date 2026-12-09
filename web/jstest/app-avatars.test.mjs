// Member avatars in the family app come only from the member's profile (the
// API's `avatar`), else the default derived from the member id, so every
// device shows the same look. Picks a device kept before avatars were saved
// to the profile are deleted at boot and never drawn.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { installFetch, walk } from './harness.mjs';
import { bootFamilyApp, familyRoutes, installFamilyBrowser } from './family-app-boot.mjs';
import { defaultLook } from '../app/js/util.js';

const LEGACY_LOOK_KEY = 'chorus.app.looks';

let $app;

beforeEach(() => {
  ({ $app } = installFamilyBrowser());
});

const avatarsIn = (root) => walk(root)
  .filter((n) => n.tagName === 'SPAN' && n.classList.contains('avatar'))
  .map((n) => ({ buddy: n.textContent, color: (n.className.match(/\btheme-(\w+)/) || [])[1] }));

test('the profile avatar wins over an old per-device pick, which boot deletes', async () => {
  const saved = { id: 'm-1', name: 'Sam', points: 0, has_pin: false, avatar: { buddy: '🐼', color: 'mint' } };
  const unsaved = { id: 'm-2', name: 'Ada', points: 0, has_pin: false, avatar: null };
  localStorage.setItem(LEGACY_LOOK_KEY, JSON.stringify({
    'm-1': { buddy: '🦖', color: 'coral' },
    'm-2': { buddy: '🦖', color: 'coral' },
  }));
  installFetch(familyRoutes({ members: [saved, unsaved] }));

  await bootFamilyApp('#/home');

  assert.equal(localStorage.getItem(LEGACY_LOOK_KEY), null);
  assert.deepEqual(avatarsIn($app), [{ buddy: '🐼', color: 'mint' }, defaultLook('m-2')]);
});
