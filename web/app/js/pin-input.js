import { input } from './dom.js';
import { LIMITS } from './contract.gen.js';

// A PIN is masked text, not a password field, so password managers don't
// offer to save it or overlay the page.
const pinPattern = `[0-9]{${LIMITS.PIN_DIGITS}}`;
export const validPin = (value) => new RegExp(`^(?:${pinPattern})$`).test(value);
export const pinInput = () => input({ class: 'input pin-input', type: 'text', inputMode: 'numeric', autocomplete: 'off', maxLength: LIMITS.PIN_DIGITS, pattern: pinPattern, placeholder: '•'.repeat(LIMITS.PIN_DIGITS), attrs: { 'data-1p-ignore': true, 'data-bwignore': true, 'data-lpignore': 'true' } });
