import { test } from 'node:test';
import assert from 'node:assert/strict';
import { buttons, click, installFetch, submit } from './harness.mjs';
import { clearTokens } from '../app/js/api.js';
import { bootFamilyApp, FAMILY_HOUSEHOLD, FAMILY_MEMBER, familyRoutes, field, installFamilyBrowser } from './family-app-boot.mjs';

const hp = '/households/h-1';
const cases = [
  { title: 'member add', hash: '#/grownups/family', label: 'Name', max: 50, method: 'POST', path: `${hp}/family-members`, key: 'name', missing: 'Please add a name.', open: (app) => click([...app.querySelectorAll('button')].find((b) => b.textContent.endsWith('Add a kid'))) },
  { title: 'member rename', hash: '#/grownups/family', label: 'Name', max: 50, method: 'PUT', path: `${hp}/family-members/m-1`, key: 'name', missing: 'Please add a name.', open: (app) => click(buttons(app, 'Edit')[0]) },
  { title: 'signup', hash: '#/signup', label: 'Your name', max: 50, method: 'POST', path: '/auth/register', key: 'display_name', missing: 'Please add your name.' },
  { title: 'household save', hash: '#/grownups/settings', label: 'Household name', max: 100, method: 'PUT', path: hp, key: 'name', missing: 'Please add a household name.' },
];

for (const c of cases) {
  for (const [alphabet, char] of [['ASCII', 'A'], ['supplementary', '😀']]) {
    test(`${c.title}: ${alphabet} names are limited by trimmed runes`, async () => {
      const { $app } = installFamilyBrowser();
      clearTokens();
      const calls = installFetch({
        ...familyRoutes(),
        [`POST ${hp}/family-members`]: ({ body }) => [201, { ...FAMILY_MEMBER, id: 'm-new', ...body }],
        [`PUT ${hp}/family-members/m-1`]: ({ body }) => [200, { ...FAMILY_MEMBER, ...body }],
        'POST /auth/register': () => [202, { message: 'Check your email to verify your address, then sign in.' }],
        [`PUT ${hp}`]: ({ body }) => [200, { ...FAMILY_HOUSEHOLD, ...body }],
      });
      const signup = c.hash === '#/signup';
      await bootFamilyApp(c.hash, { signedIn: !signup });
      if (c.open) await c.open($app);
      if (signup) {
        field($app, 'Email').querySelector('input').value = 'pat@example.test';
        field($app, 'Password').querySelector('input').value = 'test password';
      }
      const wrap = field(c.open ? document.body : $app, c.label);
      const form = wrap.parentNode;
      assert.equal(form.tagName, 'FORM');
      const name = wrap.querySelector('input');
      const error = wrap.querySelector('.field-error');
      assert.equal(name.maxLength, undefined, 'no native UTF-16 limit');
      assert.equal(name.getAttribute('maxlength'), null);
      const writes = () => calls.filter((req) => req.method !== 'GET' && req.path !== '/auth/refresh');
      for (const [value, message] of [[' \u0085\u00a0 ', c.missing], [char.repeat(c.max + 1), `Use at most ${c.max} characters.`]]) {
        name.value = value;
        await submit(form);
        assert.equal(error.textContent, message);
        assert.equal(name.getAttribute('aria-invalid'), 'true');
        assert.deepEqual(writes(), []);
      }
      const atLimit = char.repeat(c.max);
      name.value = ` \u0085${atLimit}\u00a0 `;
      await submit(form);
      assert.deepEqual(writes().map((req) => [req.method, req.path, req.body[c.key]]), [[c.method, c.path, atLimit]]);
      assert.equal(error.textContent, '');
      assert.equal(name.getAttribute('aria-invalid'), null);
    });
  }
}
