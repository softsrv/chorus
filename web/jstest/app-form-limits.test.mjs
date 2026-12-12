import { test } from 'node:test';
import assert from 'node:assert/strict';
import { buttons, click, submit, walk } from './harness.mjs';
import { clearTokens } from '../app/js/api.js';
import { LIMITS } from '../app/js/contract.gen.js';
import { addDays } from '../app/js/util.js';
import { pinPad } from '../app/js/ui.js';
import { bootFamilyApp, FAMILY_HOUSEHOLD, FAMILY_MEMBER, familyRoutes, field, FIXTURE_TIME, installFamilyBrowser, installFamilyFetch } from './family-app-boot.mjs';

const hp = '/households/h-1';
const cases = [
  { title: 'member add', hash: '#/grownups/family', label: 'Name', max: 50, method: 'POST', path: `${hp}/family-members`, key: 'name', missing: 'Please add a name.', open: (app) => click([...app.querySelectorAll('button')].find((b) => b.textContent.endsWith('Add a kid'))) },
  { title: 'member rename', hash: '#/grownups/family', label: 'Name', max: 50, method: 'PUT', path: `${hp}/family-members/m-1`, key: 'name', missing: 'Please add a name.', open: (app) => click(buttons(app, 'Edit')[0]) },
  { title: 'signup', hash: '#/signup', label: 'Your name', max: 50, method: 'POST', path: '/auth/register', key: 'display_name', missing: 'Please add your name.' },
  { title: 'household save', hash: '#/grownups/settings', label: 'Household name', max: 100, method: 'PUT', path: hp, key: 'name', missing: 'Please add a household name.' },
];

for (const c of cases) {
  for (const [alphabet, char] of [['ASCII', 'A'], ['supplementary', '😀']]) {
    test(`${c.title}: ${alphabet} names are limited by trimmed runes`, async (t) => {
      const { $app } = installFamilyBrowser();
      clearTokens();
      const calls = installFamilyFetch(t, {
        ...familyRoutes(),
        [`POST ${hp}/family-members`]: ({ body }) => [201, { ...FAMILY_MEMBER, id: 'm-new', name: body.name, has_pin: Boolean(body.pin), points: 0 }],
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

const digits = LIMITS.PIN_DIGITS;
const exactPin = '7'.repeat(digits);
const badPins = [exactPin.slice(1), `${exactPin}7`, '７'.repeat(digits)];

for (const member of [true, false]) {
  test(`${member ? 'Optional member' : 'Grown-up'} PIN uses the generated ASCII digit count`, async (t) => {
    const { $app } = installFamilyBrowser();
    clearTokens();
    const path = `${hp}/${member ? 'family-members' : 'admin-pin'}`;
    const method = member ? 'POST' : 'PUT';
    const calls = installFamilyFetch(t, {
      ...familyRoutes({ members: [] }),
      [`${method} ${path}`]: () => member ? [201, FAMILY_MEMBER] : [200, { set: true }],
    });
    await bootFamilyApp(member ? '#/grownups/family' : '#/grownups/settings');
    async function open() {
      if (member) {
        await click(buttons($app, 'Add your first kid')[0]);
        field(document.body, 'Name').querySelector('input').value = 'Sam';
      }
      return field(member ? document.body : $app, member ? 'Secret code (optional)' : 'Grown-up PIN');
    }
    if (member) assert.ok($app.textContent.includes(`optional ${digits}-digit secret code`));
    const wrap = await open();
    const input = wrap.querySelector('input');
    assert.equal(input.maxLength, digits);
    assert.equal(input.pattern, `[0-9]{${digits}}`);
    assert.equal(input.placeholder, '•'.repeat(digits));
    if (member) assert.ok(wrap.textContent.includes(`${digits} digits. Kids type it to open their page.`));
    const writes = () => calls.filter((c) => c.method === method && c.path === path).map((c) => c.body);
    for (const value of member ? badPins : ['', ...badPins]) {
      input.value = value;
      await submit(wrap.parentNode);
      assert.equal(wrap.querySelector('.field-error').textContent, `Use exactly ${digits} digits.`);
      assert.deepEqual(writes(), []);
    }
    input.value = exactPin;
    await submit(wrap.parentNode);
    assert.deepEqual(writes(), [member ? { name: 'Sam', pin: exactPin } : { pin: exactPin }]);
    if (member) {
      const optional = await open();
      optional.querySelector('input').value = '';
      await submit(optional.parentNode);
      assert.deepEqual(writes(), [{ name: 'Sam', pin: exactPin }, { name: 'Sam' }]);
    }
  });
}

test('PIN pad displays and waits for the generated digit count', async () => {
  installFamilyBrowser();
  const checked = [];
  const result = pinPad({ title: 'Enter PIN', check: (pin) => { checked.push(pin); return true; } });
  const dots = document.body.querySelector('.pin-dots');
  const live = document.body.querySelector('[aria-live=polite]');
  const seven = buttons(document.body, '7')[0];
  assert.equal(dots.children.length, digits);
  for (let i = 0; i < digits; i++) {
    assert.equal(live.textContent, `${i} of ${digits} digits`);
    assert.equal([...dots.children].filter((dot) => dot.classList.contains('on')).length, i);
    assert.deepEqual(checked, []);
    await click(seven);
  }
  assert.equal(live.textContent, `${digits} of ${digits} digits`);
  assert.deepEqual(checked, [exactPin]);
  assert.equal(await result, exactPin);
});

for (const [action, sign] of [['Give stars', 1], ['Take stars', -1]]) {
  test(`${action}: accepts the adjustment cap but blocks larger amounts inline`, async (t) => {
    const { $app } = installFamilyBrowser();
    clearTokens();
    const path = `${hp}/family-members/m-1/points-adjustments`;
    const calls = installFamilyFetch(t, { ...familyRoutes(), [`POST ${path}`]: () => [200, FAMILY_MEMBER] });
    await bootFamilyApp('#/grownups/family');
    await click(buttons($app, 'Stars ±')[0]);
    const wrap = field(document.body, 'How many stars?');
    const amount = wrap.querySelector('input');
    const error = wrap.querySelector('.field-error');
    const button = buttons(document.body, action)[0];
    const max = LIMITS.MAX_ADJUST_POINTS_MAGNITUDE;
    const writes = () => calls.filter((req) => req.method !== 'GET' && req.path !== '/auth/refresh');
    assert.equal(amount.min, LIMITS.MIN_ADJUST_POINTS_MAGNITUDE);
    assert.equal(amount.max, max);

    amount.value = String(max + 1);
    await click(button);
    assert.equal(error.textContent, `Use at most ${max} stars.`);
    assert.equal(amount.getAttribute('aria-invalid'), 'true');
    assert.deepEqual(writes(), []);

    amount.value = String(max);
    await click(button);
    assert.deepEqual(writes().map((req) => [req.path, req.body]), [[path, { points: sign * max, reason: '' }]]);
    assert.equal(error.textContent, '');
  });
}

test('vacation enforces the Go lead time and inclusive trip length', async (t) => {
  const { $app } = installFamilyBrowser();
  clearTokens();
  const path = `${hp}/vacations`;
  const calls = installFamilyFetch(t, {
    ...familyRoutes(),
    [`GET ${path}`]: () => [200, { items: [] }],
    [`POST ${path}`]: ({ body }) => [201, { ...body, id: 'v-1', created_at: FIXTURE_TIME }],
  });
  await bootFamilyApp('#/grownups/family');
  await click(walk($app).find((node) => node.tagName === 'BUTTON' && node.textContent.endsWith('Plan a vacation')));
  const start = field(document.body, 'First day away');
  const end = field(document.body, 'Last day away');
  const startIn = start.querySelector('input');
  const endIn = end.querySelector('input');
  const form = document.body.querySelector('dialog').querySelector('form');
  const today = startIn.value;
  const lead = LIMITS.MAX_VACATION_LEAD_DAYS;
  const days = LIMITS.MAX_VACATION_DAYS;
  const writes = () => calls.filter((req) => req.method === 'POST' && req.path !== '/auth/refresh');
  assert.equal(startIn.max, addDays(today, lead));
  assert.equal(endIn.max, addDays(today, days - 1));

  endIn.value = startIn.value = addDays(today, lead + 1);
  await submit(form);
  assert.equal(start.querySelector('.field-error').textContent, `Pick a day within the next ${lead} days.`);
  assert.deepEqual(writes(), []);

  startIn.value = addDays(today, lead);
  endIn.value = addDays(startIn.value, days);
  await submit(form);
  assert.equal(end.querySelector('.field-error').textContent, `A vacation can be up to ${days} days.`);
  assert.deepEqual(writes(), []);

  endIn.value = addDays(startIn.value, days - 1);
  await submit(form);
  assert.deepEqual(writes().map((req) => [req.path, req.body]), [[path, {
    start_date: startIn.value, end_date: endIn.value, member_ids: [FAMILY_MEMBER.id],
  }]]);
});
