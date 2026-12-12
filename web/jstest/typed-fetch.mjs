// installTypedFetch: installFetch, plus a check of every request body a stub
// handler receives and every JSON fixture it returns against the generated
// per-route types (wire-check.mjs). Both clients opt in. A violation fails
// the owning test at teardown, even if client code catches an error.
//
// The stub's routes live in a registry this module owns (typedRoutes): every
// handler key is checked against API_ROUTES at the moment it is registered,
// at install or any time after, whether or not a request ever reaches it. A
// key may name a route pattern with {name} segments where the route has them
// (`GET /households/h1/family-members/{memberID}/points-history`): it answers
// any concrete path of that shape, and an exact key wins over a pattern.
// A plain routes object handed to installTypedFetch is copied into a registry
// and frozen, so a later write to it throws instead of going unseen; a suite
// that adds routes after install registers them on the typedRoutes registry.
//
// A request to a route with no stub handler gets installFetch's 404 and its
// body is not checked. A request body is checked before its handler runs, so
// a handler that throws cannot hide a request violation.

import { installFetch } from './harness.mjs';
import { REAL, findRoute, checkRequest, checkResponse } from './wire-check.mjs';

const scopes = new WeakMap();

// Only the intentional checker regression drains its own diagnostics.
export function takeViolations(t) {
  return scopes.get(t).violations.splice(0);
}

function scopeFor(t) {
  if (scopes.has(t)) return scopes.get(t);
  const original = globalThis.fetch;
  const scope = { violations: [], active: true };
  scopes.set(t, scope);
  t.after(() => {
    scope.active = false;
    globalThis.fetch = original;
    scopes.delete(t);
    if (scope.violations.length) throw new Error(`wire contract violations:\n  ${scope.violations.join('\n  ')}`);
  });
  return scope;
}

const malformed = new WeakSet();

// deliberatelyMalformed tags one fixture body whose wrong shape is the point
// of the test (the client's handling of a bad server reply); only that very
// object skips the response check. A reason is required.
export function deliberatelyMalformed(body, why) {
  if (typeof why !== 'string' || why.trim() === '') throw new Error('deliberatelyMalformed needs a reason');
  if (body === null || typeof body !== 'object') throw new Error('deliberatelyMalformed tags an object or array body');
  malformed.add(body);
  return body;
}

const splitKey = (key) => {
  const space = key.indexOf(' ');
  return space < 0 ? null : [key.slice(0, space), key.slice(space + 1)];
};
const segments = (p) => p.split('/').filter((s) => s !== '');
const isParam = (seg) => /^\{.+\}$/.test(seg);

// patternHandler is the handler of the registered pattern key that matches
// method and path, the one with the most literal segments winning.
function patternHandler(table, method, path) {
  const want = segments(path);
  let best;
  let bestLiterals = -1;
  for (const key of Object.keys(table)) {
    const split = splitKey(key);
    if (!split || split[0] !== method) continue;
    const have = segments(split[1]);
    if (have.length !== want.length || !have.some(isParam)) continue;
    let literals = 0;
    if (!have.every((seg, i) => isParam(seg) || (seg === want[i] && ++literals > 0))) continue;
    if (literals > bestLiterals) { best = table[key]; bestLiterals = literals; }
  }
  return best;
}

const contracts = new WeakMap(); // registry -> its contract

// typedRoutes makes a route registry for installTypedFetch, holding the
// handlers of initial. Every handler key, added now or later (assignment or
// defineProperty), that names no route of contract is recorded as a
// violation when it is added.
export function typedRoutes(t, initial = {}, contract = REAL) {
  const scope = scopeFor(t);
  const reported = new Set();
  const register = (key, value) => {
    if (typeof key !== 'string' || typeof value !== 'function' || reported.has(key)) return;
    const split = splitKey(key);
    if (split && findRoute(split[0], split[1], contract.routes)) return;
    reported.add(key);
    if (scope.active) scope.violations.push(`${key}: handler registered for a route missing from API_ROUTES`);
  };
  const table = {};
  const registry = new Proxy(table, {
    set(target, key, value) {
      register(key, value);
      target[key] = value;
      return true;
    },
    defineProperty(target, key, desc) {
      register(key, desc.value ?? desc.get);
      return Reflect.defineProperty(target, key, desc);
    },
    get(target, key) {
      if (typeof key !== 'string' || key in target) return target[key];
      const split = splitKey(key);
      return split ? patternHandler(target, split[0], split[1]) : undefined;
    },
  });
  for (const [key, value] of Object.entries(initial)) registry[key] = value;
  contracts.set(registry, { t, contract });
  return registry;
}

// Plain route tables are copied; use a typedRoutes registry for later writes.
export function installTypedFetch(t, routes, contract, resolve) {
  if (!contracts.has(routes)) {
    routes = typedRoutes(t, Object.freeze(routes), contract);
  }
  const own = contracts.get(routes);
  if (t !== own.t || (contract && contract !== own.contract)) {
    throw new Error('installTypedFetch: a typedRoutes registry belongs to its original test and contract');
  }
  const scope = scopeFor(t);
  const withRoute = (req, phase, check) => {
    if (!scope.active) return;
    const found = findRoute(req.method, req.path, own.contract.routes);
    if (!found) {
      if (phase === 'request') scope.violations.push(`${req.method} ${req.path}: matched fixture has no API_ROUTES entry`);
      return;
    }
    for (const problem of check(found.route)) {
      scope.violations.push(`${req.method} ${req.path} ${phase} ${problem}`);
    }
  };
  return installFetch(routes, {
    resolve,
    request: (req) => withRoute(req, 'request', (route) => checkRequest(route, req.body, own.contract)),
    response: (req, status, body) => {
      if (!malformed.has(body)) {
        withRoute(req, `response ${status}`, (route) => checkResponse(route, status, body, own.contract));
      }
    },
  });
}
