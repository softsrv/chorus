// Test-only checks for the JSON shapes in the Go-generated API catalog.
import { API_ROUTES, API_TYPES } from '../app/js/contract.gen.js';

const catalog = Object.entries(API_ROUTES).map(([route, shapes]) => ({
  route, segments: route.split('/'), ...shapes,
}));
const parameter = (segment) => /^\{\w+\}$/.test(segment);
// Prefer a literal at the first differing segment (e.g. birthdays over {memberID}).
catalog.sort((a, b) => {
  for (let i = 0; i < Math.min(a.segments.length, b.segments.length); i++) {
    const order = Number(parameter(a.segments[i])) - Number(parameter(b.segments[i]));
    if (order) return order;
  }
  return 0;
});

function routeFor(route) {
  const parts = route.split('?')[0].split('/');
  return catalog.find(({ segments }) => segments.length === parts.length &&
    segments.every((segment, i) => segment === parts[i] || (parts[i] && parameter(segment))));
}

function reject(field, expected, value) {
  const actual = value === null ? 'null' : Array.isArray(value) ? 'array' : typeof value;
  throw new Error(`${field}: expected ${expected}, got ${actual}`);
}

function object(value, field) {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) reject(field, 'object', value);
}

function check(type, value, field, requireFields) {
  if (type.endsWith('|null')) {
    if (value === null) return;
    type = type.slice(0, -5);
  }
  if (type.startsWith('@')) {
    object(value, field);
    const shape = API_TYPES[type.slice(1)];
    if (!shape) throw new Error(`${field}: unknown contract type ${type}`);
    for (const key of Object.keys(value)) {
      const descriptor = Object.hasOwn(shape, key) ? shape[key] : shape[`${key}?`];
      if (!descriptor) throw new Error(`${field}.${key}: undeclared field`);
      check(descriptor, value[key], `${field}.${key}`, requireFields);
    }
    if (requireFields) {
      for (const key of Object.keys(shape)) {
        if (!key.endsWith('?') && !Object.hasOwn(value, key)) throw new Error(`${field}.${key}: missing field`);
      }
    }
    return;
  }
  if (type.startsWith('[')) {
    if (!Array.isArray(value)) reject(field, type, value);
    for (let i = 0; i < value.length; i++) check(type.slice(1, -1), value[i], `${field}[${i}]`, requireFields);
    return;
  }
  // UUIDs and dates are JSON strings; their format and domain rules belong to Go.
  const ok = type === 'integer' ? Number.isInteger(value) :
    type === 'number' ? Number.isFinite(value) :
    type === 'bool' ? typeof value === 'boolean' :
    ['string', 'uuid', 'date', 'datetime'].includes(type) && typeof value === 'string';
  if (!ok) reject(field, type, value);
}

function validate(route, direction, validateBody) {
  try {
    const entry = routeFor(route);
    if (!entry) throw new Error('route not in generated contract');
    return validateBody(entry[direction]);
  } catch (error) {
    throw new Error(`Family payload ${direction} ${route}: ${error.message}`, { cause: error });
  }
}

export function checkFamilyRequest(route, parse) {
  return validate(route, 'request', (type) => {
    let body;
    try {
      body = parse();
    } catch {
      throw new Error('body: malformed JSON');
    }
    if (type === null) {
      if (body !== undefined) reject('body', 'no request body', body);
    } else if (type !== '@emptyBody' || body !== undefined) {
      // The server's decodeEmptyBody accepts either no body or {}.
      check(type, body, 'body', false);
    }
    return body;
  });
}
