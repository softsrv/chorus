// One kid's page in the grown-ups' Family tab (web/app/js/grownups-member.js),
// booted through family-app-boot.mjs: the family list links to it, it shows
// the stars per day with averages, and Remove needs the kid's first name typed.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { buttons, click, settle, submit, walk } from './harness.mjs';
import { bootFamilyApp, field, installFamilyBrowser, installFamilyFetch, familyRoutes, FAMILY_MEMBER, toastText } from './family-app-boot.mjs';
import { grownupsMemberRoute, grownupsRoute } from '../app/js/nav.js';

let $app;
let installFetch;

beforeEach((t) => {
  ({ $app } = installFamilyBrowser());
  installFetch = (routes) => installFamilyFetch(t, routes);
});

const hp = '/households/h-1';
const KID = { ...FAMILY_MEMBER, name: 'Sam Lee' };
const sheetNode = () => walk(document.body).filter((n) => n.tagName === 'DIALOG').at(-1);
const writes = (calls) => calls.filter((c) => c.method !== 'GET' && c.path !== '/auth/refresh');
const stat = (label) => walk($app).find((n) => n.className === 'stat' && n.textContent.includes(label));
const CONFIRM = 'Type “Sam” to confirm';
// openRemove taps Remove; its handler waits on the sheet, so it is not awaited
// here: the returned promise settles once the sheet has closed.
async function openRemove() {
  const tapped = click(buttons($app, 'Remove from family')[0]);
  await settle();
  return { tapped };
}

// Ten days: Sam joined on the 5th, so averages count the 5th to the 10th.
const DAYS = ['01', '02', '03', '04', '05', '06', '07', '08', '09', '10'].map((d, i) => ({ date: `2026-12-${d}`, stars: [9, 9, 0, 0, 4, 0, 2, 6, 0, 3][i] }));

async function openKid({ stars, members = [KID], extra = {} } = {}) {
  const calls = installFetch({
    ...familyRoutes({ members }),
    [`GET ${hp}/vacations`]: () => [200, { items: [] }],
    [`GET ${hp}/family-members/birthdays`]: () => [200, { items: [{ member_id: KID.id, birthday: '2018-03-04', age: 8, word_age: null }] }],
    [`GET ${hp}/family-members/m-1/stars-per-day`]: stars || (() => [200, { days: DAYS, member_since: '2026-12-05' }]),
    [`DELETE ${hp}/family-members/m-1`]: () => [204, null],
    ...extra,
  });
  await bootFamilyApp(grownupsMemberRoute(KID.id));
  return calls;
}

test('each kid on the Family tab links to their own page, with no buttons on the row', async () => {
  installFetch({ ...familyRoutes({ members: [KID] }), [`GET ${hp}/vacations`]: () => [200, { items: [] }], [`GET ${hp}/family-members/birthdays`]: () => [200, { items: [] }] });
  await bootFamilyApp(grownupsRoute('family'));
  const row = walk($app).find((n) => n.tagName === 'A' && n.textContent.includes('Sam Lee'));
  assert.equal(row.href, grownupsMemberRoute('m-1'));
  assert.equal(buttons($app, 'Edit').length, 0);
  assert.equal(buttons($app, 'Stars ±').length, 0);
  assert.equal(walk($app).filter((n) => n.tagName === 'BUTTON' && /Remove/.test(n.textContent)).length, 0);
});

test('the kid page has Stars ±, Edit and Remove, and shows the averages from the days since they joined', async () => {
  const calls = await openKid();
  assert.match($app.textContent, /Sam Lee/);
  assert.match($app.textContent, /🎂 Age 8/);
  assert.equal(buttons($app, 'Stars ±').length, 1);
  assert.equal(buttons($app, 'Edit').length, 1);
  assert.equal(buttons($app, 'Remove from family').length, 1);
  assert.ok(calls.some((c) => c.method === 'GET' && c.path === `${hp}/family-members/m-1/stars-per-day`));
  // 4 + 0 + 2 + 6 + 0 + 3 = 15 stars over 6 days: 2.5 a day, 17.5 a week.
  assert.match(stat('Average per day').textContent, /^2\.5/);
  assert.match(stat('Average per week').textContent, /^17\.5/);
  assert.match(stat('Total').textContent, /^15/);
  assert.match($app.textContent, /Last 10 days/);
  assert.match($app.textContent, /Averages count from .*when Sam Lee joined/);
  const dots = walk($app).filter((n) => n.className.startsWith('chart-dot'));
  assert.equal(dots.length, DAYS.length, 'one dot per day');
  assert.equal(walk($app).filter((n) => n.tagName === 'PATH').length, 2, 'the line and the area under it');
});

test('when the stars cannot load the rest of the page still works', async () => {
  await openKid({ stars: () => [500, { error: { code: 'internal', message: 'Oops.' } }] });
  assert.match($app.textContent, /Couldn’t load Sam Lee’s stars/);
  assert.equal(buttons($app, 'Edit').length, 1);
  assert.equal(buttons($app, 'Remove from family').length, 1);
});

test('a kid who is not in the family shows a way back', async () => {
  await openKid({ members: [] });
  assert.match($app.textContent, /Not in the family/);
  assert.equal(buttons($app, 'Back to the family').length, 1);
});

test('Remove stays off until the first name is typed, refuses paste, then deletes and goes back', async () => {
  const calls = await openKid();
  const { tapped } = await openRemove();
  const s = sheetNode();
  const wrap = field(s, CONFIRM);
  const box = wrap.querySelector('input');
  const yes = buttons(s, 'Remove')[0];
  assert.equal(yes.disabled, true);

  const type = async (text) => { box.value = text; for (const fn of box.listeners.input) await fn({ target: box }); };
  await type('Sa');
  assert.equal(yes.disabled, true);
  await type('Sam Lee');
  assert.equal(yes.disabled, true, 'the first name only');

  let prevented = false;
  for (const fn of box.listeners.paste) fn({ preventDefault() { prevented = true; } });
  assert.equal(prevented, true);
  assert.match(wrap.textContent, /type the name instead of pasting/);

  await submit(s.querySelector('form'));
  assert.deepEqual(writes(calls), [], 'a wrong name sends nothing');
  assert.match(wrap.textContent, /That isn’t “Sam”/);

  await type('sam');
  assert.equal(yes.disabled, false);
  await submit(s.querySelector('form'));
  await tapped;
  assert.deepEqual(writes(calls).map((c) => [c.method, c.path]), [['DELETE', `${hp}/family-members/m-1`]]);
  assert.match(toastText(), /Sam Lee was removed/);
  assert.equal(location.hash, grownupsRoute('family'));
});

test('cancelling the Remove sheet sends nothing', async () => {
  const calls = await openKid();
  const { tapped } = await openRemove();
  await click(buttons(sheetNode(), 'Cancel')[0]);
  await tapped;
  assert.deepEqual(writes(calls), []);
});
