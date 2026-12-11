// Pure checkers of dev-client request bodies and fixture responses against the
// generated per-route wire types (API_ROUTES / API_TYPES in
// ../app/js/contract.gen.js, generated from the Go route table). No I/O besides
// reading the allowance list once; every function takes the contract to check
// against, so a test can hand it a changed copy of API_TYPES.
//
// A missing key is never a violation (fixtures are partial and the dev client
// omits some fields on purpose); an undeclared key or a wrong value kind is.
// uuid, date and datetime values are checked as strings only.

import { readFileSync } from 'node:fs';
import { API_ROUTES, API_TYPES } from '../app/js/contract.gen.js';

// The closed list of (request type, field) pairs where the dev client sends a
// numeric input as typed when it does not parse, so a string is accepted on an
// integer field: web/jstest/wire-allowances.json, key "asTyped".
export const ASTYPED = JSON.parse(readFileSync(new URL('./wire-allowances.json', import.meta.url), 'utf8')).asTyped;

export const REAL = { routes: API_ROUTES, types: API_TYPES, asTyped: ASTYPED };

const segments = (p) => p.split('/').filter((s) => s !== '');

// findRoute resolves a concrete 'METHOD /path' (no /api/v1, no query) to its
// API_ROUTES entry: a {name} segment matches any one segment, and the pattern
// with the most literal segments wins (so .../family-members/birthdays beats
// .../family-members/{memberID}). Returns { key, route } or null.
export function findRoute(method, path, routes = REAL.routes) {
  const want = segments(path);
  let best = null;
  let bestLiterals = -1;
  for (const key of Object.keys(routes)) {
    const space = key.indexOf(' ');
    if (key.slice(0, space) !== method) continue;
    const have = segments(key.slice(space + 1));
    if (have.length !== want.length) continue;
    let literals = 0;
    let ok = true;
    for (let i = 0; i < have.length && ok; i++) {
      if (/^\{.+\}$/.test(have[i])) continue;
      if (have[i] === want[i]) literals += 1;
      else ok = false;
    }
    if (ok && literals > bestLiterals) { best = { key, route: routes[key] }; bestLiterals = literals; }
  }
  return best;
}

const isObject = (v) => v !== null && typeof v === 'object' && !Array.isArray(v);

function kindOf(v) {
  if (v === null) return 'null';
  if (Array.isArray(v)) return 'array';
  if (typeof v === 'number') return Number.isInteger(v) ? 'integer' : 'number';
  return typeof v;
}

const PRIMITIVE_OK = {
  null: (v) => v === null,
  string: (v) => typeof v === 'string',
  uuid: (v) => typeof v === 'string',
  date: (v) => typeof v === 'string',
  datetime: (v) => typeof v === 'string',
  integer: (v) => Number.isInteger(v),
  bool: (v) => typeof v === 'boolean',
};

function altAccepts(alt, v) {
  if (alt.startsWith('@')) return isObject(v);
  if (alt.startsWith('[')) return Array.isArray(v);
  const ok = PRIMITIVE_OK[alt];
  return ok ? ok(v) : false;
}

// checkValue returns the problems of value v against the type spec (a string
// of '|'-joined alternatives). ctx = { types, allow(typeName, field) }; asTyped
// is true only for a direct field of a listed request pair.
function checkValue(spec, v, at, ctx, asTyped = false) {
  const alts = spec.split('|');
  const fits = alts.filter((a) => altAccepts(a, v));
  if (fits.length === 0) {
    if (asTyped && typeof v === 'string' && alts.includes('integer')) return [];
    return [`${at}: expected ${spec}, got ${kindOf(v)}`];
  }
  if (fits.some((a) => !a.startsWith('@') && !a.startsWith('['))) return [];
  const alt = fits[0];
  if (alt.startsWith('[')) {
    const elem = alt.slice(1, -1);
    return v.flatMap((item, i) => checkValue(elem, item, `${at}[${i}]`, ctx));
  }
  return checkObject(alt.slice(1), v, at, ctx);
}

function checkObject(name, obj, at, ctx) {
  const def = ctx.types[name];
  if (!def) return [`${at}: type ${name} is not in API_TYPES`];
  const fields = new Map(Object.entries(def).map(([k, spec]) => [k.replace(/\?$/, ''), spec]));
  const problems = [];
  for (const [key, val] of Object.entries(obj)) {
    if (val === undefined) continue; // dropped by JSON.stringify, as on the wire
    if (!fields.has(key)) { problems.push(`${at}.${key}: undeclared key in ${name}`); continue; }
    problems.push(...checkValue(fields.get(key), val, `${at}.${key}`, ctx, ctx.allow(name, key)));
  }
  return problems;
}

const noAllowance = () => false;
const allowFrom = (asTyped) => (type, field) => (asTyped[type] || []).includes(field);

// checkRequest: problems of a request body against the route's request type.
// A route with no request type takes no body.
export function checkRequest(route, body, { types, asTyped } = REAL) {
  if (route.request === null) {
    return body === undefined ? [] : ['body: sent to a route with no request type'];
  }
  if (body === undefined) return [];
  return checkValue(route.request, body, 'body', { types, allow: allowFrom(asTyped) });
}

// checkResponse: problems of a 2xx fixture response. A 204 with a null body
// always passes; a null body at any other 2xx must be on a null-response
// route; a body on a null-response route must be null.
export function checkResponse(route, status, body, { types } = REAL) {
  const wire = body === undefined ? null : JSON.parse(JSON.stringify(body));
  if (status === 204 && wire === null) return [];
  if (route.response === null) return wire === null ? [] : ['body: 2xx body on a route with no response type must be null'];
  if (wire === null) return [`body: null at status ${status} on a route whose response is ${route.response}`];
  return checkValue(route.response, wire, 'body', { types, allow: noAllowance });
}
