// Shared fixture checks against the generated Go wire contract. Requests
// check supplied fields only; replies also require non-optional fields.
// uuid, date and datetime are wire strings, not format checks.

import { readFileSync } from 'node:fs';
import { API_ERROR_TYPES, API_ROUTES, API_TYPES } from '../app/js/contract.gen.js';

// The closed list of (request type, field) pairs where the dev client sends a
// numeric input as typed when it does not parse, so a string is accepted on an
// integer field: web/jstest/wire-allowances.json, key "asTyped".
export const ASTYPED = JSON.parse(readFileSync(new URL('./wire-allowances.json', import.meta.url), 'utf8')).asTyped;

export const REAL = {
  routes: Object.fromEntries(Object.entries(API_ROUTES).map(([key, route]) => [key.replace(' /api/v1/', ' /'), route])),
  types: API_TYPES, asTyped: ASTYPED,
};
export const FAMILY = { ...REAL, asTyped: {} };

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
  number: (v) => Number.isFinite(v),
  '{string}': (v) => isObject(v) && Object.values(v).every((s) => typeof s === 'string'),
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
  if (ctx.required) {
    for (const key of Object.keys(def)) {
      if (!key.endsWith('?') && !Object.hasOwn(obj, key)) problems.push(`${at}.${key}: missing required key in ${name}`);
    }
  }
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

export function checkResponse(route, status, body, { types } = REAL) {
  let wire;
  try {
    wire = body === undefined ? null : JSON.parse(JSON.stringify(body));
  } catch {
    return ['body: fixture is not JSON serializable'];
  }
  if (status < 200 || status >= 300) {
    return checkValue('@ErrorBody', wire, 'body', { types: API_ERROR_TYPES, allow: noAllowance, required: true });
  }
  const empty = route.response === null;
  if (status === 204 && (!empty || wire !== null)) {
    return ['body: 204 requires a bodyless route and no JSON'];
  }
  if (empty) return wire === null ? [] : ['body: unexpected JSON on a bodyless route'];
  return checkValue(route.response, wire, 'body', { types, allow: noAllowance, required: true });
}
