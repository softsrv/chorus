// QuestParty family app: boot, session restore and the hash router.
//
//   #/            landing (signed out) or the member picker (signed in)
//   #/signin, #/signup, #/forgot
//   #/verify, #/reset   emailed links (/verify-email, /reset-password)
//   #/home        who's here? (member picker)
//   #/m/<id>      one family member's page
//   #/grownups[/<tab>]
//   #/grownups/family/<id>  one kid's page for the grown-ups
import { api, hasStoredSession, refresh, session } from './api.js';
import { h, mount } from './dom.js';
import { authView, forgotView, landingView, resetView, signOut, verifyLinkView, verifyView } from './auth.js';
import { homeView } from './home.js';
import { memberView, stopMemberPolling } from './member.js';
import { grownupsView } from './grownups.js';
import { empty, errorText, loading } from './ui.js';
import { dropLegacyLooks, resetStore, store } from './store.js';
import { ROUTES, go, onNavigate, route } from './nav.js';
import { emailLinkRoute } from './util.js';

dropLegacyLooks();

const root = document.getElementById('app');
const PUBLIC = new Set(['', 'signin', 'signup', 'forgot']);

// loadFamily reads the signed-in admin's household and its members. The first
// verified sign-in creates the household server-side, so one is expected.
async function loadFamily() {
  const res = await api('GET', '/households');
  let hh = (res.items || [])[0];
  if (!hh) hh = await api('POST', '/households', { name: `${session.user?.display_name || 'Our'}’s family`, timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC' });
  store.household = hh;
  const members = await api('GET', `/households/${hh.id}/family-members`);
  store.members = members.items || [];
}

// An emailed link opens a real path (/verify-email?token=…). Keep its token
// in memory only and swap the URL for the hash route, so the token leaves the
// address bar and browser history.
let linkToken = '';
const emailLink = emailLinkRoute(location.pathname, location.search);
if (emailLink) {
  linkToken = emailLink.token;
  history.replaceState(null, '', `/${emailLink.hash}`);
}

// takeLinkToken hands the emailed token to one view: it is single use.
function takeLinkToken() {
  const token = linkToken;
  linkToken = '';
  return token;
}

let restoring = null;

// ensureSession resolves true when there is a usable session, restoring one
// from the stored refresh token on first use.
async function ensureSession() {
  if (session.user) return true;
  if (!hasStoredSession()) return false;
  restoring = restoring || refresh().finally(() => { restoring = null; });
  return restoring;
}

async function render() {
  stopMemberPolling();
  const { name, args } = route();
  window.scrollTo(0, 0);

  // Emailed links work whoever is signed in here: verifying signs in as that
  // grown-up, and a reset signs every device out.
  if (name === 'verify') {
    resetStore();
    if (await verifyLinkView(root, takeLinkToken())) go(ROUTES.home);
    return;
  }
  if (name === 'reset') {
    resetStore();
    resetView(root, takeLinkToken());
    return;
  }

  const signedIn = await ensureSession();
  if (!signedIn) {
    resetStore();
    if (name === 'signin' || name === 'signup') authView(root, name);
    else if (name === 'forgot') forgotView(root);
    else if (name) go(ROUTES.signin);
    else landingView(root);
    return;
  }
  if (PUBLIC.has(name)) { go(ROUTES.home); return; }

  if (!session.user.email_verified) {
    verifyView(root, { onVerified: () => render(), onSignOut: async () => { await signOut(); resetStore(); go(ROUTES.landing); } });
    return;
  }
  if (!store.household) {
    mount(root, loading());
    try {
      await loadFamily();
    } catch (err) {
      mount(root, h('div', { class: 'page narrow' }, empty('🙈', 'We couldn’t open your family', errorText(err), h('button', { class: 'btn btn-grape', text: 'Try again', onclick: render }))));
      return;
    }
  }

  if (name === 'home') homeView(root);
  else if (name === 'm' && args[0]) await memberView(root, args[0]);
  else if (name === 'grownups') await grownupsView(root, args[0], args[1]);
  else go(ROUTES.home);
}

onNavigate(() => { render().catch(console.error); });
window.addEventListener('hashchange', () => { render().catch(console.error); });
window.addEventListener('chorus:signed-out', () => { resetStore(); go(ROUTES.signin); });
render().catch(console.error);
