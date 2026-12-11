// installTypedFetch: installFetch, plus a check of every request body a stub
// handler receives and every 2xx fixture it returns against the generated
// per-route types (wire-check.mjs). Only the dev-client tests that boot
// web/static/js use it; a violation is recorded and fails the test in the
// afterEach below, so a client that swallows the request error cannot hide it.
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

import { afterEach } from 'node:test';
import { installFetch } from './harness.mjs';
import { REAL, findRoute, checkRequest, checkResponse } from './wire-check.mjs';

let violations = [];

// takeViolations returns and clears what the current test recorded (the
// checker's own tests drain what they provoke on purpose).
export function takeViolations() {
  const out = violations;
  violations = [];
  return out;
}

afterEach(() => {
  const found = takeViolations();
  if (found.length > 0) throw new Error(`wire contract violations:\n  ${found.join('\n  ')}`);
});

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
export function typedRoutes(initial = {}, contract = REAL) {
  const reported = new Set();
  const register = (key, value) => {
    if (typeof key !== 'string' || typeof value !== 'function' || reported.has(key)) return;
    const split = splitKey(key);
    if (split && findRoute(split[0], split[1], contract.routes)) return;
    reported.add(key);
    violations.push(`${key}: handler registered for a route missing from API_ROUTES`);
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
  contracts.set(registry, contract);
  return registry;
}

function check(handler, contract) {
  return (req) => {
    const where = `${req.method} ${req.path}`;
    const found = findRoute(req.method, req.path, contract.routes);
    if (!found) return handler(req); // its key was reported when it was registered
    for (const p of checkRequest(found.route, req.body, contract)) violations.push(`${where} request ${p}`);
    const result = handler(req);
    const [status, body] = result;
    if (status >= 200 && status < 300 && !(body !== null && typeof body === 'object' && malformed.has(body))) {
      for (const p of checkResponse(found.route, status, body, contract)) violations.push(`${where} response ${status} ${p}`);
    }
    return result;
  };
}

// installTypedFetch installs the checked stub over routes: a typedRoutes
// registry (which carries its own contract), or a plain object, which is
// copied into a registry over contract and frozen.
export function installTypedFetch(routes, contract = REAL) {
  let registry = routes;
  if (!contracts.has(routes)) {
    registry = typedRoutes(routes, contract);
    Object.freeze(routes);
  } else if (contract !== REAL && contract !== contracts.get(routes)) {
    throw new Error('installTypedFetch: a typedRoutes registry carries its own contract');
  }
  const own = contracts.get(registry);
  return installFetch(new Proxy({}, {
    get(_, key) {
      const handler = registry[key];
      return typeof key === 'string' && typeof handler === 'function' ? check(handler, own) : handler;
    },
  }));
}
