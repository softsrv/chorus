import { runeLength } from './util.js';
import { LIMITS } from './contract.gen.js';

export function passwordGuidance(min) {
  const max = LIMITS.PASSWORD_MAX_BYTES;
  if (min === null) return `Default minimum: ${LIMITS.PASSWORD_MIN_BYTES_FLOOR} bytes (this server may require more). Maximum: ${max} bytes.`;
  return `Minimum: ${min} bytes. Maximum: ${max} bytes.` + (min > max ? ' No password can meet both limits; contact your administrator.' : '');
}

export function passwordProblem(value, min) {
  const length = new TextEncoder().encode(value).length;
  const floor = min ?? LIMITS.PASSWORD_MIN_BYTES_FLOOR;
  const max = LIMITS.PASSWORD_MAX_BYTES;
  if (floor > max) return 'No password can meet both limits; contact your administrator.';
  if (length < floor) return `Use at least ${floor} bytes.`;
  if (length > max) return `Use at most ${max} bytes.`;
  return '';
}

// Go validates trimmed Unicode code points, not the UTF-16 units counted by
// native maxlength. Validate on submit so users can see which field is too long.
export function textProblem(value, min, max, missing) {
  const length = runeLength(value);
  if (length < min) return missing;
  if (length > max) return `Use at most ${max} characters.`;
  return '';
}
