// Special event quests in the family app (web/app/js), booted through
// family-app-boot.mjs: the quest form (claim 1.18), a member's cards and fold
// (1.19) and the Done section and admin row (1.20). The server decides
// `available`, `event_state` and `event_done`; these tests feed those fields.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { click, submit, walk } from './harness.mjs';
import { bootFamilyApp, check, field, installFamilyBrowser, installFamilyFetch, isHidden, familyQuest as quest, savedFamilyQuest, familyRoutes, toastText } from './family-app-boot.mjs';

let $app;
let installFetch;

beforeEach((t) => {
  ({ $app } = installFamilyBrowser());
  installFetch = (routes) => installFamilyFetch(t, routes);
});

const classOf = (n) => (n.className || '').split(/\s+/);
const find = (root, pred) => walk(root).find(pred) || null;
const buttonEnding = (root, suffix) => find(root, (n) => n.tagName === 'BUTTON' && n.textContent.endsWith(suffix));

// ── fixtures ────────────────────────────────────────────────────────────────
const OPEN = { event_start_date: '2031-12-20', event_end_date: '2031-12-22', event_state: 'open', event_done: false, available: true };

// ── the quest form (1.18) ───────────────────────────────────────────────────
const sheetNode = () => walk(document.body).filter((n) => n.tagName === 'DIALOG').at(-1);

async function openForm(quests = [], label = 'New quest') {
  const calls = installFetch({
    ...familyRoutes({ quests }),
    'POST /households/h-1/quests': (req) => [201, savedFamilyQuest('q-new', req.body)],
    'PUT /households/h-1/quests/q-ev': (req) => [200, savedFamilyQuest('q-ev', req.body)],
    'PUT /households/h-1/quests/q-norm': (req) => [200, savedFamilyQuest('q-norm', req.body)],
  });
  await bootFamilyApp('#/grownups/quests');
  await click(label === 'New quest' ? buttonEnding($app, 'New quest') : walk($app).filter((n) => n.tagName === 'BUTTON' && n.textContent === 'Edit')[0]);
  return calls;
}

// The date inputs are read through their labelled fields: [first day, last day].
const dateInputs = (root) => ['First day', 'Last day (optional)'].map((label) => {
  const inp = field(root, label).querySelector('input');
  assert.equal(inp.type, 'date', `${label} is a date input`);
  return inp;
});
// The Special event switch: the checkbox inside the label that names it (the form has other checkboxes).
const eventBox = (root) => find(root, (n) => n.tagName === 'INPUT' && n.type === 'checkbox' && n.parentNode.textContent.startsWith('Special event'));
const saved = (calls) => calls.filter((c) => c.method !== 'GET' && c.path.startsWith('/households/h-1/quests'));
const daysField = (root) => field(root, 'Number of days');

for (const days of [null, 5, 30]) {
  test(`the repeat number box shows ${days ?? 1} on ${days === null ? 'New' : 'Edit'}`, async () => {
    if (days === null) await openForm();
    else await openForm([quest('q-norm', 'Feed the cat', { repeat_days: days })], 'Edit');
    const repeat = daysField(sheetNode());
    const box = repeat.querySelector('input');
    assert.ok(!isHidden(repeat));
    assert.equal(repeat.querySelector('select'), null);
    assert.equal(box.type, 'number');
    assert.ok(!box.disabled && !box.readOnly);
    assert.equal(box.value, String(days ?? 1));
  });
}

for (const mode of ['New quest', 'Edit']) {
  test(`${mode} refuses invalid repeat days inline and saves a corrected value`, async () => {
    const calls = await openForm(mode === 'Edit' ? [quest('q-norm', 'Feed the cat')] : [], mode);
    const s = sheetNode();
    const form = s.querySelector('form');
    field(s, 'Quest name').querySelector('input').value = 'Feed the cat';
    const repeat = daysField(s);
    const box = repeat.querySelector('input');
    const error = repeat.querySelector('.field-error');
    for (const [value, badInput] of [['', false], ['0', false], ['-1', false], ['1.5', false], ['abc', false], ['1e2', false], ['5', true]]) {
      box.value = value;
      // The Node DOM harness does not model native validity.
      box.validity = { badInput };
      await submit(form);
      assert.equal(saved(calls).length, 0, `no save for ${JSON.stringify({ value, badInput })}`);
      assert.match(error.textContent, /whole number of days/);
      assert.ok(s.open && !isHidden(repeat));
    }
    box.value = '5';
    box.validity = { badInput: false };
    await submit(form);
    assert.deepEqual(saved(calls).map((req) => req.body.repeat_days), [5]);
    assert.equal(error.textContent, '');
  });
}

test('Special event hides the repeat and streak fields, shows the dates, and a blank end is sent as the start', async () => {
  const calls = await openForm();
  const s = sheetNode();
  const repeat = daysField(s);
  const streak = field(s, 'Streak bonus (optional)');
  const first = field(s, 'First day');
  assert.ok(isHidden(first), 'dates start hidden');
  assert.ok(!isHidden(repeat) && !isHidden(streak));

  // Values typed before turning the switch on must not leak into the body.
  repeat.querySelector('input').value = '7';
  streak.querySelector('input').value = '4';
  field(s, 'Quest name').querySelector('input').value = 'Birthday clean-up';
  await check(eventBox(s));
  assert.ok(isHidden(repeat) && isHidden(streak), 'repeat and streak are hidden');
  assert.ok(!isHidden(first) && !isHidden(field(s, 'Last day (optional)')), 'dates are shown');

  first.querySelector('input').value = '2031-12-20';
  await submit(s.querySelector('form'));
  const [req] = saved(calls);
  assert.equal(req.method, 'POST');
  assert.equal(req.body.event_start_date, '2031-12-20');
  assert.equal(req.body.event_end_date, '2031-12-20', 'a blank last day is one day');
  assert.equal(req.body.repeat_days, 1);
  assert.equal(req.body.streak_bonus, 0);
});

test('a range is sent as typed, and a normal quest sends null dates and keeps its repeat', async () => {
  let calls = await openForm();
  let s = sheetNode();
  field(s, 'Quest name').querySelector('input').value = 'Trip chores';
  await check(eventBox(s));
  const [startIn, endIn] = dateInputs(s);
  startIn.value = '2031-12-20';
  endIn.value = '2031-12-27';
  await submit(s.querySelector('form'));
  assert.deepEqual([saved(calls)[0].body.event_start_date, saved(calls)[0].body.event_end_date], ['2031-12-20', '2031-12-27']);

  ({ $app } = installFamilyBrowser());
  calls = await openForm();
  s = sheetNode();
  field(s, 'Quest name').querySelector('input').value = 'Feed the cat';
  daysField(s).querySelector('input').value = '5';
  await submit(s.querySelector('form'));
  const [req] = saved(calls);
  assert.equal(req.method, 'POST');
  assert.equal(req.body.event_start_date, null);
  assert.equal(req.body.event_end_date, null);
  assert.equal(req.body.repeat_days, 5);
});

test('a missing first day is refused on that field and nothing is sent', async () => {
  const calls = await openForm();
  const s = sheetNode();
  field(s, 'Quest name').querySelector('input').value = 'Dated';
  await check(eventBox(s));
  dateInputs(s)[0].value = '';
  await submit(s.querySelector('form'));
  assert.equal(saved(calls).length, 0);
  assert.match(field(s, 'First day').textContent, /Pick the first day/);
});

test('editing an event quest shows its dates, round-trips them and the hidden age range on PUT', async () => {
  const ev = quest('q-ev', 'Holiday clean-up', { ...OPEN, min_age: 6, max_age: 12 });
  const calls = await openForm([ev], 'Edit');
  const s = sheetNode();
  assert.ok(eventBox(s).checked, 'Special event is on');
  const repeat = daysField(s);
  assert.ok(isHidden(repeat), 'repeat is hidden for an event');
  repeat.querySelector('input').value = '';
  assert.deepEqual(dateInputs(s).map((n) => n.value), ['2031-12-20', '2031-12-22']);

  await submit(s.querySelector('form'));
  const [req] = saved(calls);
  assert.equal(req.method, 'PUT');
  assert.equal(req.path, '/households/h-1/quests/q-ev');
  assert.equal(req.body.repeat_days, 1);
  assert.equal(req.body.event_start_date, '2031-12-20');
  assert.equal(req.body.event_end_date, '2031-12-22');
  assert.equal(req.body.min_age, 6);
  assert.equal(req.body.max_age, 12);
});

for (const days of [1, 5]) {
  test(`editing a normal quest sends ${days} days and leaves the event dates unset`, async () => {
    const calls = await openForm([quest('q-norm', 'Feed the cat', { repeat_days: 7 })], 'Edit');
    const s = sheetNode();
    assert.ok(!eventBox(s).checked);
    daysField(s).querySelector('input').value = String(days);
    await submit(s.querySelector('form'));
    const [req] = saved(calls);
    assert.equal(req.method, 'PUT');
    assert.equal(req.path, '/households/h-1/quests/q-norm');
    assert.equal(req.body.event_start_date, null);
    assert.equal(req.body.event_end_date, null);
    assert.equal(req.body.repeat_days, days);
  });
}

for (const mode of ['New quest', 'Edit']) {
  test(`${mode} refuses repeats above 365 inline and saves 365`, async () => {
    const editing = mode === 'Edit';
    const calls = await openForm(editing ? [quest('q-norm', 'Feed the cat')] : [], mode);
    const s = sheetNode();
    field(s, 'Quest name').querySelector('input').value = 'Feed the cat';
    const repeat = daysField(s);
    const box = repeat.querySelector('input');
    const error = repeat.querySelector('.field-error');
    const form = s.querySelector('form');
    assert.equal(String(box.max), '365');
    for (const value of ['366', '2147483648', '9'.repeat(309)]) {
      box.value = value;
      await submit(form);
      assert.equal(saved(calls).length, 0);
      assert.match(error.textContent, /at most 365 days/);
      assert.ok(s.open && !isHidden(repeat));
    }
    box.value = '365';
    await submit(form);
    assert.deepEqual(saved(calls).map((req) => [req.method, req.body.repeat_days]), [[editing ? 'PUT' : 'POST', 365]]);
    assert.equal(error.textContent, '');
  });
}

test('Edit shows a legacy repeat above 365 and requires a lower value to save', async () => {
  const calls = await openForm([quest('q-norm', 'Feed the cat', { repeat_days: 400 })], 'Edit');
  const s = sheetNode();
  const repeat = daysField(s);
  const box = repeat.querySelector('input');
  const form = s.querySelector('form');
  assert.equal(box.value, '400');
  await submit(form);
  assert.equal(saved(calls).length, 0);
  assert.equal(box.value, '400');
  assert.match(repeat.querySelector('.field-error').textContent, /at most 365 days/);
  assert.ok(s.open && !isHidden(repeat));

  box.value = '364';
  await submit(form);
  assert.deepEqual(saved(calls).map((req) => [req.method, req.path, req.body.repeat_days]),
    [['PUT', '/households/h-1/quests/q-norm', 364]]);
});

test('a repeat_days error from the API stays visible on the open sheet', async () => {
  const message = 'must be at most 365 days';
  const calls = installFetch({
    ...familyRoutes(),
    'POST /households/h-1/quests': () => [422, { error: { code: 'validation_failed', message: 'Invalid input.', fields: { repeat_days: message } } }],
  });
  await bootFamilyApp('#/grownups/quests');
  await click(buttonEnding($app, 'New quest'));
  const s = sheetNode();
  const repeat = daysField(s);
  field(s, 'Quest name').querySelector('input').value = 'Feed the cat';
  repeat.querySelector('input').value = '365';
  await submit(s.querySelector('form'));

  assert.deepEqual(saved(calls).map((req) => [req.method, req.body.repeat_days]), [['POST', 365]]);
  assert.equal(repeat.querySelector('.field-error').textContent, message);
  assert.equal(toastText(), '', 'the field shows the message instead of a toast');
  assert.ok(s.open && !isHidden(repeat));
});

for (const key of ['event_start_date', 'event_end_date']) {
  test(`a 422 on ${key} is shown on that field and the form stays open`, async () => {
    const calls = installFetch({
      ...familyRoutes(),
      'POST /households/h-1/quests': () => [422, { error: { code: 'validation_failed', message: 'Invalid input.', fields: { [key]: `bad ${key}` } } }],
    });
    await bootFamilyApp('#/grownups/quests');
    await click(buttonEnding($app, 'New quest'));
    const s = sheetNode();
    field(s, 'Quest name').querySelector('input').value = 'Dated';
    await check(eventBox(s));
    await submit(s.querySelector('form'));

    assert.equal(calls.filter((c) => c.method === 'POST').length, 1);
    const label = key === 'event_start_date' ? 'First day' : 'Last day (optional)';
    assert.equal(field(s, label).querySelector('.field-error').textContent, `bad ${key}`);
    const other = key === 'event_start_date' ? 'Last day (optional)' : 'First day';
    assert.equal(field(s, other).querySelector('.field-error').textContent, '');
    assert.equal(toastText(), '', 'no toast: the field shows it');
    assert.ok(s.open, 'the form stays open');
  });
}

// ── a member's cards (1.19, 1.20) ───────────────────────────────────────────
async function openMember(quests) {
  installFetch(familyRoutes({ quests }));
  await bootFamilyApp('#/m/m-1');
}

const sectionOf = (title) => {
  const head = find($app, (n) => n.tagName === 'H2' && n.textContent === title);
  return head ? head.parentNode.parentNode : null;
};
const fold = () => find($app, (n) => n.tagName === 'DETAILS');
const cardOf = (root, name) => walk(root).filter((n) => n.tagName === 'ARTICLE' && n.textContent.includes(name))[0] || null;
const tagline = () => find($app, (n) => classOf(n).includes('tagline')).textContent;
const chips = (card) => walk(card).filter((n) => classOf(n).includes('chip')).map((n) => n.textContent);

test('an open event is in the available list with a special-event chip and its dates, and no repeat chip', async () => {
  await openMember([quest('e1', 'Birthday clean-up', OPEN)]);
  const pick = sectionOf('Pick a quest');
  const card = cardOf(pick, 'Birthday clean-up');
  assert.ok(card, 'listed under Pick a quest');
  const texts = chips(card);
  assert.ok(texts.some((t) => t.endsWith('Special event')), texts.join('|'));
  assert.ok(texts.some((t) => /Dec/.test(t) && /20/.test(t) && /22/.test(t) && /2031/.test(t)), `window dates in ${texts.join('|')}`);
  assert.ok(!texts.some((t) => /Every/.test(t)), 'no repeat chip');
  assert.ok(buttonEnding(card, 'Let’s do it!'), 'can be accepted');
  assert.equal(tagline(), 'Ready for an adventure? Pick a quest!');
});

test('a normal quest keeps its repeat chip and Back date', async () => {
  await openMember([
    quest('n1', 'Feed the cat', { repeat_days: 7 }),
    quest('n2', 'Vacuum', { available: false, available_at: '2031-12-09T05:00:00Z' }),
  ]);
  assert.ok(chips(cardOf(sectionOf('Pick a quest'), 'Feed the cat')).some((t) => /Every week/.test(t)));
  assert.ok(chips(cardOf(fold(), 'Vacuum')).some((t) => /Back/.test(t)));
});

test('an event not open yet or already ended rests in the fold labelled Starts or Ended, never Back', async () => {
  await openMember([
    quest('b', 'Before event', { event_start_date: '2031-12-24', event_end_date: '2031-12-26', event_state: 'before', available: false, available_at: null }),
    // available_at is set after the window, as the server does when it is done; it must not read as Back.
    quest('a', 'After event', { event_start_date: '2031-12-01', event_end_date: '2031-12-02', event_state: 'ended', available: false, available_at: '2031-12-03T06:00:00Z' }),
  ]);
  assert.equal(sectionOf('Pick a quest').textContent.includes('event'), false);
  assert.match(fold().textContent, /Resting & taken \(2\)/);
  const before = chips(cardOf(fold(), 'Before event'));
  const after = chips(cardOf(fold(), 'After event'));
  assert.ok(before.some((t) => /Starts .*Dec.*24/.test(t)), before.join('|'));
  assert.ok(after.some((t) => /Ended .*Dec.*2/.test(t)), after.join('|'));
  for (const list of [before, after]) {
    assert.ok(list.some((t) => t.endsWith('Special event')));
    assert.ok(!list.some((t) => /Back|Every/.test(t)), list.join('|'));
  }
  assert.equal(sectionOf('Done'), null);
});

test('an event with a completion being checked is in the fold as Being checked, not Done', async () => {
  await openMember([quest('c', 'Checked event', { ...OPEN, available: false, awaiting_approval: true, event_done: true })]);
  assert.equal(sectionOf('Done'), null, 'not in the Done section');
  const texts = chips(cardOf(fold(), 'Checked event'));
  assert.ok(texts.some((t) => t.endsWith('Being checked')));
  assert.ok(!texts.some((t) => t.endsWith('Done')));
});

// ── the Done section (1.20) ────────────────────────────────────────────────
test('a done event is in its own Done section with a Done chip and no button, outside the pick list, empty state, greeting and fold', async () => {
  await openMember([quest('d', 'Finished event', { ...OPEN, available: false, event_done: true })]);
  const done = sectionOf('Done');
  assert.ok(done, 'a Done section');
  const card = cardOf(done, 'Finished event');
  assert.ok(chips(card).some((t) => t.endsWith('Done')));
  assert.equal(walk(card).filter((n) => n.tagName === 'BUTTON').length, 0, 'no button on a done card');

  const pick = sectionOf('Pick a quest');
  assert.equal(cardOf(pick, 'Finished event'), null, 'not in Pick a quest');
  assert.match(pick.textContent, /All the quests are taken/, 'the empty state still shows');
  assert.equal(find(pick, (n) => classOf(n).includes('count')), null, 'not counted');
  assert.equal(tagline(), 'All caught up. You’re awesome!');
  assert.equal(fold(), null, 'nothing in the Resting & taken fold');
});

test('done events do not change the pick count or the greeting beside an available quest', async () => {
  await openMember([
    quest('d', 'Finished event', { ...OPEN, available: false, event_done: true }),
    quest('n', 'Feed the cat'),
  ]);
  const pick = sectionOf('Pick a quest');
  assert.equal(find(pick, (n) => classOf(n).includes('count')).textContent, '1');
  assert.equal(tagline(), 'Ready for an adventure? Pick a quest!');
  assert.equal(find(sectionOf('Done'), (n) => classOf(n).includes('count')).textContent, '1');
});

test('a re-dated quest with a stale completed_at but event_done false is not shown as done', async () => {
  await openMember([quest('r', 'Re-dated event', { ...OPEN, completed_at: '2031-11-01T10:00:00Z', event_done: false })]);
  assert.equal(sectionOf('Done'), null);
  assert.ok(cardOf(sectionOf('Pick a quest'), 'Re-dated event'), 'open again');
});

// ── the admin list row (1.20) ───────────────────────────────────────────────
test('the admin row shows an event label and window instead of a repeat label, and Done or Being checked', async () => {
  installFetch(familyRoutes({
    quests: [
      quest('n', 'Feed the cat', { repeat_days: 7 }),
      quest('o', 'Open event', OPEN),
      quest('d', 'Done event', { ...OPEN, available: false, event_done: true }),
      quest('c', 'Checked event', { ...OPEN, available: false, event_done: true, awaiting_approval: true }),
      quest('b', 'Future event', { event_start_date: '2031-12-24', event_end_date: '2031-12-24', event_state: 'before', available: false }),
    ],
  }));
  await bootFamilyApp('#/grownups/quests');
  const row = (name) => find($app, (n) => classOf(n).includes('gu-item') && n.textContent.includes(name)).querySelector('.gi-sub').textContent;

  assert.match(row('Feed the cat'), /Every week · Ready to pick/);
  for (const name of ['Open event', 'Done event', 'Checked event', 'Future event']) {
    assert.match(row(name), /🎉/, name);
    assert.doesNotMatch(row(name), /Every/, name);
  }
  assert.match(row('Open event'), /🎉 .*Dec.*20.*22.*Ready to pick/);
  assert.match(row('Done event'), /· Done$/);
  assert.match(row('Checked event'), /· Being checked$/);
  assert.match(row('Future event'), /Not open yet/);
});
