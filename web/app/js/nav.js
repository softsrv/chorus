// Hash navigation, and the one owner of the app's hash routes: every link and
// redirect is built from ROUTES, memberRoute() or grownupsRoute(), never a
// '#/...' literal elsewhere (TestApp_HashRoutesOwnedByNav). These are page
// routes, not API paths. app.js registers the renderer; views call go() to
// move, which re-renders even when the hash is already the target.
export const ROUTES = Object.freeze({
  landing: '#/',
  signin: '#/signin',
  signup: '#/signup',
  forgot: '#/forgot',
  verify: '#/verify',
  reset: '#/reset',
  home: '#/home',
  grownups: '#/grownups',
});

export const memberRoute = (id) => `#/m/${encodeURIComponent(id)}`;

export const grownupsRoute = (tab) => (tab ? `${ROUTES.grownups}/${encodeURIComponent(tab)}` : ROUTES.grownups);

// grownupsMemberRoute is one kid's page in the grown-ups' Family tab.
export const grownupsMemberRoute = (id) => `${grownupsRoute('family')}/${encodeURIComponent(id)}`;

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
