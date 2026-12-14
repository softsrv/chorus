// Shared browser and API fixtures for the dev client's Family tab tests. Every
// reply is wire-complete and checked by the typed-fetch checker.
import { installBrowser, settle, walk, click } from './harness.mjs';
import { installTypedFetch } from './typed-fetch.mjs';
import { household, member, tokens } from './fixtures/dev-wire.mjs';
import * as withHistory from './fixtures/family-member-history.fixture.mjs';

export const H = 'h1';
export const HP = `/households/${H}`;
export const err = (status, code, message = code) => [status, { error: { code, message } }];

function familyRoutes(srv) {
  const r = {
    'POST /auth/refresh': () => [200, tokens({
      access_token: 'at', refresh_token: 'rt',
      user: { id: 'u1', email: 'p@example.com', display_name: 'Parent', email_verified: true },
    })],
    'GET /households': () => [200, { items: [household({ id: H, name: 'Home', timezone: 'UTC', role: 'admin' })] }],
    [`GET ${HP}/admin-pin`]: () => [200, { set: srv.adminPinSet }],
    [`POST ${HP}/family-members`]: (q) => srv.addMember(q),
    [`POST ${HP}/admin-pin/verify`]: (q) => (q.body.pin === srv.adminPin ? [200, {}] : err(403, 'wrong_pin', 'Wrong PIN.')),
    [`GET ${HP}/quests`]: () => [200, { items: srv.quests, next_offset: null }],
    [`GET ${HP}/combos`]: () => [200, { items: [] }],
    'GET /quest-library': () => [200, { items: [] }],
    [`GET ${HP}/quests/pending`]: () => [200, { items: [] }],
    [`GET ${HP}/reward-redemptions/pending`]: () => [200, { items: [] }],
    [`GET ${HP}/family-members`]: () => [200, { items: srv.members.map(member) }],
    [`GET ${HP}/family-members/birthdays`]: () => srv.birthdays(),
    [`GET ${HP}/quest-schedules`]: (q) => srv.listSchedules(q),
    [`POST ${HP}/quest-schedules`]: (q) => srv.createSchedule(q),
    [`GET ${HP}/vacations`]: (q) => srv.listVacations(q),
    [`POST ${HP}/vacations`]: (q) => srv.createVacation(q),
  };
  const byId = (q, list, answer, at = -1) => {
    const item = list.find((x) => x.id === q.path.split('/').at(at));
    return item ? answer(q, item) : err(404, 'not_found', 'Not found.');
  };
  const forMember = (q, answer) => byId(q, srv.members, answer, -2);
  return {
    ...r,
    [`DELETE ${HP}/quest-schedules/{scheduleID}`]: (q) => byId(q, srv.schedules, srv.deleteSchedule),
    [`DELETE ${HP}/vacations/{vacationID}`]: (q) => byId(q, srv.vacations, srv.deleteVacation),
    [`GET ${HP}/family-members/{memberID}/points-history`]: (q) => forMember(q, srv.history),
    [`GET ${HP}/family-members/{memberID}/reward-history`]: (q) => forMember(q, srv.rewardHistory),
    [`GET ${HP}/family-members/{memberID}/upcoming-quests`]: (q) => forMember(q, srv.upcoming),
    [`POST ${HP}/family-members/{memberID}/points-adjustments`]: (q) => forMember(q, srv.adjust),
    [`POST ${HP}/family-members/{memberID}/verify`]: (q) => forMember(q, (_, m) => ((q.body.pin || '') === '' && !m.has_pin ? [200, member(m)] : err(403, 'wrong_pin'))),
  };
}

export function setupFamily(t) {
  const env = installBrowser();
  sessionStorage.setItem('chorus.refresh_token', 'rt');
  const srv = {
    adminPinSet: false,
    adminPin: '9999',
    members: withHistory.members,
    addMember: () => err(500, 'unexpected', 'no add member stub'),
    birthdays: () => [200, { items: [] }],
    history: (_, m) => [200, { items: srv.fixture.pointsHistory[m.id] }],
    rewardHistory: () => [200, { items: [] }],
    adjust: () => err(500, 'unexpected', 'no adjust stub'),
    fixture: withHistory,
    // Scheduled quests: the household's quests for the Quest select, and the
    // household's schedules (every member's; the view filters to its member).
    quests: [],
    schedules: [],
    listSchedules: () => [200, { items: srv.schedules }],
    createSchedule: () => err(500, 'unexpected', 'no schedule stub'),
    deleteSchedule: (_, s) => { srv.schedules = srv.schedules.filter((x) => x !== s); return [204, null]; },
    // The viewed member's upcoming scheduled quests (soonest first).
    upcoming: () => [200, { items: [] }],
    // The household's vacations (admin-PIN gated), as the API lists them.
    vacations: [],
    listVacations: () => [200, { items: srv.vacations }],
    createVacation: () => err(500, 'unexpected', 'no vacation stub'),
    deleteVacation: (_, v) => { srv.vacations = srv.vacations.filter((x) => x !== v); return [204, null]; },
  };
  const routes = () => familyRoutes(srv);
  const calls = installTypedFetch(t, routes());
  const openFamily = async () => {
    await click(walk(env.$app).find((n) => n.tagName === 'A' && n.textContent === 'Family'));
    await settle();
  };
  return { env, srv, routes, calls, openFamily };
}

// Module-level handles for suites that share one setup per test (main's
// resetFamily/openFamily shape); setupFamily is the single owner of the setup.
export let env;
export let srv;
export let calls;
let current;

export function resetFamily(t) {
  current = setupFamily(t);
  ({ env, srv, calls } = current);
}

export const openFamily = () => current.openFamily();
