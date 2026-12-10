// Go validates trimmed Unicode code points, not the UTF-16 units counted by
// native maxlength. Validate on submit so users can see which field is too long.
export function textProblem(value, min, max, missing) {
  const length = [...value].length;
  if (length < min) return missing;
  if (length > max) return `Use at most ${max} characters.`;
  return '';
}
