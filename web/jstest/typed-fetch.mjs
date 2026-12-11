// installTypedFetch: installFetch, plus a check of every request body a stub
// handler receives and every 2xx fixture it returns against the generated
// per-route types (wire-check.mjs). Only the dev-client tests that boot
// web/static/js use it; a violation is recorded and fails the test in the
// afterEach below, so a client that swallows the request error cannot hide it.
//
// A request to a route with no stub handler gets installFetch's 404 and its
// body is not checked. A handler for a route missing from API_ROUTES is
// reported when a request reaches it.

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

function check(handler, contract) {
  return (req) => {
    const where = `${req.method} ${req.path}`;
    const found = findRoute(req.method, req.path, contract.routes);
    const result = handler(req);
    if (!found) {
      violations.push(`${where}: handler registered for a route missing from API_ROUTES`);
      return result;
    }
    for (const p of checkRequest(found.route, req.body, contract)) violations.push(`${where} request ${p}`);
    const [status, body] = result;
    if (status >= 200 && status < 300 && !(body !== null && typeof body === 'object' && malformed.has(body))) {
      for (const p of checkResponse(found.route, status, body, contract)) violations.push(`${where} response ${status} ${p}`);
    }
    return result;
  };
}

export function installTypedFetch(routes, contract = REAL) {
  return installFetch(new Proxy({}, {
    get(_, key) {
      const handler = routes[key];
      return typeof key === 'string' && typeof handler === 'function' ? check(handler, contract) : handler;
    },
  }));
}
