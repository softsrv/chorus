// Boots the FAMILY app (web/app/js, served at the site root) in node, on top of
// harness.mjs's minimal DOM and routed fetch stub. harness.mjs's own loadApp
// boots the legacy dev client (web/static/js); use this file for anything under
// web/app/js. Only fetch (the server) is replaced: the app's modules run as
// shipped.
//
//   const { $app } = installFamilyBrowser();       // in beforeEach
//   installFamilyFetch(t, familyRoutes({ quests: [...] })); // in the test
//   await bootFamilyApp('#/grownups/quests');      // sign in + route + settle
//
// installFamilyBrowser() -> { $app, document, window, replaced }
//   installBrowser() plus what the family views need: compound querySelector /
//   querySelectorAll ('input, select', 'input[type=date]', 'div.field'; no
//   descendant combinators), classList, focus(), removeAttribute(), a <dialog>
//   showModal()/close() stub (sheets append to document.body), reduced motion
//   on (sheets close at once), requestAnimationFrame, document.addEventListener,
//   no-op timers (toasts and polling never fire), window.scrollTo, and a
//   history.replaceState that moves location silently and records the URL in
//   `replaced`. location.hash starts '' and is a plain property: assigning it
//   (the app's go()) does not fire hashchange.
// familyRoutes(opts) -> routes for installFamilyFetch (merge or spread your own over
//   it). opts: household, members, quests, rewards, user. Defaults give a
//   verified admin with one PIN-less member ('m-1') in household 'h-1' (zone
//   America/Chicago) and no admin PIN. Add 'PUT /households/h-1/quests/<id>'
//   etc. yourself and read the recorded calls installFetch returns.
// bootFamilyApp(urlOrHash, { signedIn = true }) -> imports a fresh app.js at
//   that route (an emailed-link path such as '/verify-email?token=x', or a
//   '#/...' hash), after resetting the app's store; signedIn stores a refresh
//   token so the app restores a session through POST /auth/refresh.
// Test helpers: byText(root, text) and field(root, label) find nodes, isHidden
//   (node) reads the .hidden class up the tree, check(node, on) ticks a
//   checkbox and fires change, change(node) fires change, toastText() reads
//   the toasts; harness.mjs's click, submit, settle, walk, buttons still apply.
import { installBrowser, installFetch, settle, walk } from './harness.mjs';
import { checkFamilyRequest, checkFamilyResponse } from './family-payload-contract.mjs';

// A reinstall swaps routes, not the test's record of contract failures. Even
// a rejection handled by the app is reported by the owning test at teardown.
const failuresByTest = new WeakMap();
export function installFamilyFetch(t, routes) {
  let failures = failuresByTest.get(t);
  if (!failures) {
    failures = [];
    failuresByTest.set(t, failures);
    t.after(() => {
      if (failures.length) throw new Error(failures.map((error) => error.message).join('\n'));
    });
  }
  const record = (check) => (...args) => {
    try {
      return check(...args);
    } catch (error) {
      failures.push(error);
      throw error;
    }
  };
  return installFetch(routes, { request: record(checkFamilyRequest), response: record(checkFamilyResponse) });
}

export const REFRESH_KEY = 'chorus.app.refresh_token';
export const FIXTURE_TIME = '2025-01-01T00:00:00Z';
export const FAMILY_USER = { id: 'u-1', email: 'pat@example.test', display_name: 'Pat', email_verified: true, has_password: true, created_at: FIXTURE_TIME };
export const FAMILY_TOKENS = {
  access_token: 'fake-access', refresh_token: 'fake-refresh', user: FAMILY_USER, token_type: 'Bearer',
  access_token_expires_at: '2099-01-01T00:00:00Z', refresh_token_expires_at: '2099-02-01T00:00:00Z',
};
export const FAMILY_HOUSEHOLD = { id: 'h-1', name: 'Pat’s family', timezone: 'America/Chicago', role: 'admin', created_at: FIXTURE_TIME, updated_at: FIXTURE_TIME };
export const FAMILY_MEMBER = {
  id: 'm-1', household_id: FAMILY_HOUSEHOLD.id, name: 'Sam', points: 12, has_pin: false,
  avatar: null, points_percent: 100, created_at: FIXTURE_TIME, updated_at: FIXTURE_TIME,
};

// Base wire fixture, with each suite supplying the fields relevant to its flow.
export function familyQuest(id, name, overrides = {}) {
  return {
    id, name, household_id: FAMILY_HOUSEHOLD.id, library_id: null, notes: '', points: 5,
    repeat_days: 1, streak_bonus: 0, shareable: false, shared: false, teamwork_bonus: 0,
    min_age: null, max_age: null, for_member_id: null, ineligible_member_ids: [],
    claimed_by: null, claimed_at: null, claim_expires_at: null, completed_at: null,
    participants: [], awaiting_approval: false, available: true, available_at: null,
    event_start_date: null, event_end_date: null, event_state: 'none', event_done: false,
    member_stars: [], word: null, word_of_the_day: false, created_at: FIXTURE_TIME, updated_at: FIXTURE_TIME,
    ...overrides,
  };
}

// Make a quest reply from serialized form input. Nullable input numbers can
// use server defaults, whereas those same fields in the reply are integers.
export function savedFamilyQuest(id, body) {
  return familyQuest(id, body.name, {
    ...body, points: body.points ?? 0, repeat_days: body.repeat_days ?? 1,
    teamwork_bonus: body.teamwork_bonus ?? 0, streak_bonus: body.streak_bonus ?? 0,
    shareable: body.shareable ?? false,
  });
}

// ── selectors ───────────────────────────────────────────────────────────────
const classes = (n) => (n.className || '').split(/\s+/).filter(Boolean);

// One compound selector: tag?, then any of .class, #id, [attr], [attr=value].
function matchesCompound(node, sel) {
  const re = /^([a-zA-Z][\w-]*)?((?:[.#][\w-]+|\[[^\]]+\])*)$/;
  const m = re.exec(sel.trim());
  if (!m) throw new Error(`family-app-boot: unsupported selector "${sel}"`);
  if (m[1] && node.tagName !== m[1].toUpperCase()) return false;
  for (const part of m[2].match(/[.#][\w-]+|\[[^\]]+\]/g) || []) {
    if (part[0] === '.') { if (!classes(node).includes(part.slice(1))) return false; } else if (part[0] === '#') { if (node.id !== part.slice(1)) return false; } else {
      const [, name, value] = /^\[([\w-]+)(?:=["']?([^\]"']*)["']?)?\]$/.exec(part);
      const prop = ['type', 'name', 'value', 'id'].includes(name) && node[name] ? String(node[name]) : null;
      const have = prop ?? node.getAttribute(name);
      if (have === null || (value !== undefined && have !== value)) return false;
    }
  }
  return true;
}

const matches = (node, selector) => selector.split(',').some((s) => matchesCompound(node, s));

// ── environment ─────────────────────────────────────────────────────────────
export function installFamilyBrowser() {
  const env = installBrowser();
  const replaced = [];
  const proto = globalThis.Element.prototype;
  proto.focus = () => {};
  proto.removeAttribute = function removeAttribute(k) { delete this.attributes[k]; };
  proto.querySelectorAll = function querySelectorAll(selector) { return walk(this).filter((n) => matches(n, selector)); };
  proto.querySelector = function querySelector(selector) { return this.querySelectorAll(selector)[0] || null; };
  proto.showModal = function showModal() { this.open = true; };
  proto.close = function close() { this.open = false; };
  Object.defineProperty(proto, 'classList', {
    configurable: true,
    get() {
      const words = () => classes(this);
      return {
        add: (c) => { if (!words().includes(c)) this.className = [...words(), c].join(' '); },
        remove: (c) => { this.className = words().filter((w) => w !== c).join(' '); },
        toggle: (c, on) => { if (on ?? !words().includes(c)) this.classList.add(c); else this.classList.remove(c); },
        contains: (c) => words().includes(c),
      };
    },
  });
  Object.assign(env.document, { addEventListener() {}, removeEventListener() {}, visibilityState: 'visible' });
  Object.assign(env.window, {
    scrollTo() {},
    matchMedia: () => ({ matches: true }), // reduced motion: sheets close at once
  });
  Object.assign(globalThis, {
    requestAnimationFrame: () => 0,
    setTimeout: () => 0, // toasts dismiss themselves on a timer
    setInterval: () => 0, // the member page polls
    clearInterval() {},
  });
  Object.assign(globalThis.location, { pathname: '/', search: '', hash: '' });
  globalThis.history.replaceState = (_s, _t, url) => {
    replaced.push(url);
    const u = new URL(url, 'http://chorus.test');
    Object.assign(globalThis.location, { pathname: u.pathname, search: u.search, hash: u.hash });
  };
  return { ...env, replaced };
}

// The API the family app's boot, grown-ups and member views read. Spread your
// own routes over it.
export function familyRoutes({ household = FAMILY_HOUSEHOLD, members = [FAMILY_MEMBER], quests = [], rewards = [], user = FAMILY_USER } = {}) {
  const hp = `/households/${household.id}`;
  const none = () => [200, { items: [] }];
  const routes = {
    'POST /auth/refresh': () => [200, { ...FAMILY_TOKENS, user }],
    'GET /households': () => [200, { items: [household] }],
    [`GET ${hp}/family-members`]: () => [200, { items: members }],
    [`GET ${hp}/admin-pin`]: () => [200, { set: false }],
    [`GET ${hp}/quests`]: () => [200, { items: quests, next_offset: null }],
    [`GET ${hp}/quests/pending`]: none,
    [`GET ${hp}/rewards`]: () => [200, { items: rewards }],
    [`GET ${hp}/reward-redemptions/pending`]: none,
    'GET /quest-library': none,
    'GET /reward-library': none,
  };
  for (const m of members) {
    routes[`POST ${hp}/family-members/${m.id}/verify`] = () => [200, m];
    routes[`GET ${hp}/family-members/${m.id}/upcoming-quests`] = none;
    routes[`GET ${hp}/family-members/${m.id}/points-history`] = none;
    routes[`GET ${hp}/family-members/${m.id}/reward-redemptions/pending`] = none;
  }
  return routes;
}

let bootCount = 0;
// bootFamilyApp opens the app at a hash route or an emailed-link path.
export async function bootFamilyApp(urlOrHash = '#/', { signedIn = true } = {}) {
  const u = urlOrHash.startsWith('#') ? new URL(`/${urlOrHash}`, 'http://chorus.test') : new URL(urlOrHash, 'http://chorus.test');
  Object.assign(globalThis.location, { pathname: u.pathname, search: u.search, hash: u.hash });
  if (signedIn) globalThis.localStorage.setItem(REFRESH_KEY, 'fake-refresh');
  (await import('../app/js/store.js')).resetStore();
  bootCount += 1;
  await import(`../app/js/app.js?boot=${bootCount}`);
  await settle();
}

// ── test helpers ────────────────────────────────────────────────────────────
export const toastText = () => globalThis.document.getElementById('toasts').textContent;

export async function change(node) {
  for (const fn of node.listeners.change || []) await fn({ type: 'change', target: node, currentTarget: node, preventDefault() {} });
}

export async function check(node, on = true) {
  node.checked = on;
  await change(node);
}

// field finds a .field wrapper by its label text.
export const field = (root, label) => walk(root).find((n) => n.tagName === 'DIV' && classes(n).includes('field') && n.querySelector('label')?.textContent === label) || null;

// isHidden is true when the node or an ancestor carries the app's .hidden class.
export function isHidden(node) {
  for (let n = node; n; n = n.parentNode) if (n.className && classes(n).includes('hidden')) return true;
  return false;
}

export const byText = (root, text) => walk(root).filter((n) => n.childNodes.length && n.textContent === text);
