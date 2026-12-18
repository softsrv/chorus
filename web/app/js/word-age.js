import { field, input } from './dom.js';
import { LIMITS } from './contract.gen.js';

// wordAgeField is the "Word of the Day age" control on a kid's Edit sheet.
// bday is the member's entry from the birthdays list; null when there is no
// member yet (a new kid) or when that list failed to load, so a save cannot
// clear or change a word age the sheet never saw. accepted is the sheet's one
// record of what the server holds ({ word_age, ... }); save advances it.
export function wordAgeField(m, bday, accepted) {
  if (!m || !bday) return null;
  let want = accepted.word_age;
  const stored = accepted.word_age;
  const message = `Use a whole number from ${LIMITS.MIN_WORD_OF_THE_DAY_AGE} to ${LIMITS.MAX_WORD_OF_THE_DAY_AGE}, or leave it empty.`;
  const box = input({ type: 'number', inputMode: 'numeric', min: LIMITS.MIN_WORD_OF_THE_DAY_AGE, max: LIMITS.MAX_WORD_OF_THE_DAY_AGE, step: 1, value: stored === null ? '' : String(stored), placeholder: 'Same as age' });
  const el = field('Word of the Day age (optional)', box, `Daily words are picked for this age, from ${LIMITS.MIN_WORD_OF_THE_DAY_AGE} to ${LIMITS.MAX_WORD_OF_THE_DAY_AGE}. Leave empty to use their birthday. Their real age and stars don’t change.`);
  return {
    el,
    // check reads the box: empty clears, a whole number in range sets, and
    // anything else (junk text, out of range, a fraction) is refused on the field.
    check() {
      el.setError('');
      const text = box.value.trim();
      const n = text === '' ? null : Number(text);
      const ok = !box.validity?.badInput && (n === null || (Number.isInteger(n) && n >= LIMITS.MIN_WORD_OF_THE_DAY_AGE && n <= LIMITS.MAX_WORD_OF_THE_DAY_AGE));
      if (!ok) { el.setError(message); return false; }
      want = n;
      return true;
    },
    // save writes only what changed: 'set' a new age, 'clear' back to none.
    // put(wordAge) sends it. A kept value advances the shared record, so a
    // retry after a later failure does not send it again.
    async save(kind, put) {
      if (want === accepted.word_age || (want === null) !== (kind === 'clear')) return;
      await put(want);
      accepted.word_age = want;
    },
    // fail shows the server's message on the field; true when it did.
    fail(fields) {
      if (!fields.word_age) return false;
      el.setError(fields.word_age);
      return true;
    },
  };
}
