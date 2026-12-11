// installTypedFetch: installFetch, plus a check of every request body a stub
// handler receives and every 2xx fixture it returns against the generated
// per-route types (wire-check.mjs). Only the dev-client tests that boot
// web/static/js use it; a violation is recorded and fails the test in the
// afterEach below, so a client that swallows the request error cannot hide it.
//
// A request to a route with no stub handler gets installFetch's 404 and its
// body is not checked. A handler registered for a route missing from
// API_ROUTES is reported when it is installed, whether or not a request
// reaches it (one added to the routes object later, when a request reaches
// it). A request body is checked before its handler runs, so a handler that
// throws cannot hide a request violation.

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

const unknownMessage = (key) => `${key}: handler registered for a route missing from API_ROUTES`;

function check(key, handler, contract, reported) {
  return (req) => {
    const where = `${req.method} ${req.path}`;
    const found = findRoute(req.method, req.path, contract.routes);
    if (!found) {
      // Reported once: at install, or here for a handler added after it.
      if (!reported.has(key)) { reported.add(key); violations.push(unknownMessage(key)); }
      return handler(req);
    }
    for (const p of checkRequest(found.route, req.body, contract)) violations.push(`${where} request ${p}`);
    const result = handler(req);
    const [status, body] = result;
    if (status >= 200 && status < 300 && !(body !== null && typeof body === 'object' && malformed.has(body))) {
      for (const p of checkResponse(found.route, status, body, contract)) violations.push(`${where} response ${status} ${p}`);
    }
    return result;
  };
}

// unknownRoutes lists each registered handler key that names no route in the
// contract, so a mistyped key for a path no test request reaches still fails.
function unknownRoutes(routes, contract = REAL) {
  return Object.keys(routes).filter((key) => {
    if (typeof routes[key] !== 'function') return false;
    const space = key.indexOf(' ');
    return space < 0 || !findRoute(key.slice(0, space), key.slice(space + 1), contract.routes);
  });
}

export function installTypedFetch(routes, contract = REAL) {
  const reported = new Set(unknownRoutes(routes, contract));
  for (const key of reported) violations.push(unknownMessage(key));
  return installFetch(new Proxy({}, {
    get(_, key) {
      const handler = routes[key];
      return typeof key === 'string' && typeof handler === 'function' ? check(key, handler, contract, reported) : handler;
    },
  }));
}
