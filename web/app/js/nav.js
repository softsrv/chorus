// Hash navigation. app.js registers the renderer; views call go() to move,
// which re-renders even when the hash is already the target.
let render = () => {};

export function onNavigate(fn) { render = fn; }

export function go(hash) {
  if (location.hash === hash) render();
  else location.hash = hash;
}

export function route() {
  const parts = (location.hash.replace(/^#\/?/, '') || '').split('/').filter(Boolean).map(decodeURIComponent);
  return { name: parts[0] || '', args: parts.slice(1) };
}
