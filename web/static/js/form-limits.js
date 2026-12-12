import { ApiError } from './api.js';
import { LIMITS } from './contract.gen.js';
import { el } from './dom.js';

export function passwordMinimum(cfg) {
  const min = cfg?.password_min_bytes;
  return Number.isInteger(min) && min >= LIMITS.PASSWORD_MIN_BYTES_FLOOR ? min : null;
}

export function newPasswordPolicy(config) {
  const hint = el('p', { class: 'text-xs opacity-70', role: 'status', text: 'Checking this server’s password minimum…' });
  const ready = config.then((cfg) => {
    const min = passwordMinimum(cfg);
    const max = LIMITS.PASSWORD_MAX_BYTES;
    hint.textContent = min === null
      ? `Default minimum: ${LIMITS.PASSWORD_MIN_BYTES_FLOOR} bytes (this server may require more). Maximum: ${max} bytes.`
      : `Minimum: ${min} bytes. Maximum: ${max} bytes.` + (min > max ? ' No password can meet both limits; contact your administrator.' : '');
    return min;
  });
  return { hint, ready };
}

export function validateNewPassword(value, min, field) {
  const length = new TextEncoder().encode(value).length;
  const floor = min ?? LIMITS.PASSWORD_MIN_BYTES_FLOOR;
  const max = LIMITS.PASSWORD_MAX_BYTES;
  let message;
  if (floor > max) message = 'No password can meet both limits; contact your administrator.';
  else if (length < floor) message = `Use at least ${floor} bytes.`;
  else if (length > max) message = `Use at most ${max} bytes.`;
  if (message) throw new ApiError(422, { message: 'Invalid input.', fields: { [field]: message } });
}
