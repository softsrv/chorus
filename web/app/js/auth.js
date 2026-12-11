import { ApiError, DEVICE_NAME, api, clearTokens, publicApi, session, setTokens } from './api.js';
import { authConfig } from './api.js';
import { busy, emoji, field, h, input, mount } from './dom.js';
import { brand, errorText, toast } from './ui.js';
import { ROUTES, go } from './nav.js';
import { LIMITS } from './contract.gen.js';
import { textProblem } from './form-limits.js';
import { goTrim } from './util.js';

// ── Landing ───────────────────────────────────────────────────────────────
export function landingView(root) {
  const hero = document.getElementById('tpl-hero').content.cloneNode(true);
  const feature = (cls, icon, title, text) => h('div', { class: `card feature ${cls}` }, emoji(icon), h('h3', { text: title }), h('p', { text }));
  mount(root, h('div', { class: 'page' },
    h('header', { class: 'topbar' }, brand(), h('span', { class: 'spacer' }),
      h('a', { class: 'btn btn-soft btn-small', href: ROUTES.signin, text: 'Sign in' })),
    h('main', { class: 'stack-l' },
      h('section', { class: 'landing' },
        h('div', { class: 'landing-copy' },
          h('h1', {}, 'Turn chores into ', h('span', { class: 'hl', text: 'quests' }), ' your kids actually want to do.'),
          h('p', { class: 'lede', text: 'QuestParty gives every kid their own colorful page of quests to pick, stars to earn and rewards to save up for, while you keep the grown-up controls.' }),
          h('div', { class: 'cta-row' },
            h('a', { class: 'btn btn-big btn-coral', href: ROUTES.signup }, 'Start your family', emoji('🚀')),
            h('a', { class: 'btn btn-big btn-soft', href: ROUTES.signin, text: 'I have an account' }))),
        h('div', { class: 'hero' }, hero)),
      h('section', { class: 'features', attrs: { 'aria-label': 'What QuestParty does' } },
        feature('f-1', '🗺️', 'Quests, not nagging', 'Kids pick the quests they want to do today and tap “I did it!” when they’re done.'),
        feature('f-2', '⭐', 'Stars & treasure', 'Every quest earns stars. Save them up for screen time, a trip to the park or pizza night.'),
        feature('f-3', '👨‍👩‍👧', 'Made for little hands', 'Big buttons, friendly words and a secret PIN for each kid on any phone or tablet.'))),
    h('footer', { class: 'footer', text: 'Made with 💜 for busy families · QuestParty' })));
}

const serverMinimum = 'The server checks the minimum password length.';
const passwordEncoder = new TextEncoder();

function passwordProblem(value, minimum) {
  if (!value) return 'Please enter your password.';
  const bytes = passwordEncoder.encode(value).length;
  if (bytes > LIMITS.MAX_PASSWORD_BYTES) return `Use at most ${LIMITS.MAX_PASSWORD_BYTES} bytes.`;
  if (minimum !== undefined && bytes < minimum) return `Use at least ${minimum} bytes.`;
  return '';
}

// The field and minimum belong to this mount, not to the navigation root.
async function loadPasswordMinimum(password) {
  const hint = password.querySelector('.tiny');
  try {
    const minimum = (await authConfig())?.password_min_length;
    if (Number.isSafeInteger(minimum) && minimum > 0 && minimum <= LIMITS.MAX_PASSWORD_BYTES) {
      hint.textContent = `At least ${minimum} bytes.`;
      return minimum;
    }
    hint.textContent = serverMinimum;
  } catch {
    hint.textContent = serverMinimum;
  }
}

// ── Sign in / create account ──────────────────────────────────────────────
export function authView(root, mode) {
  const isSignup = mode === 'signup';
  const formError = h('div', { class: 'form-error hidden', attrs: { role: 'alert' } });
  const showFormError = (msg) => { formError.textContent = msg; formError.classList.toggle('hidden', !msg); };

  const name = field('Your name', input({ name: 'display_name', autocomplete: 'name', placeholder: 'e.g. Alex', required: true }));
  const email = field('Email', input({ name: 'email', type: 'email', autocomplete: 'email', inputMode: 'email', placeholder: 'you@example.com', required: true }));
  const password = field('Password', input({ name: 'password', type: 'password', autocomplete: isSignup ? 'new-password' : 'current-password', required: true }), isSignup ? serverMinimum : null);
  let minimum;
  const fields = { display_name: name, email, password };
  const val = (f) => f.querySelector('input').value;

  const submit = h('button', { class: 'btn btn-big btn-block btn-grape', type: 'submit', text: isSignup ? 'Create my family' : 'Sign in' });
  const form = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => { e.preventDefault(); busy(submit, send); } },
    formError, isSignup && name, email, password, submit);

  async function send() {
    showFormError('');
    Object.values(fields).forEach((f) => f.setError(''));
    // The browser's own validation is off (its bubbles don't match the app),
    // so blank and malformed fields are caught here, before any request.
    const displayName = goTrim(val(name));
    const nameMsg = isSignup && textProblem(displayName, LIMITS.MIN_DISPLAY_NAME_RUNES, LIMITS.MAX_DISPLAY_NAME_RUNES, 'Please add your name.');
    let bad = Boolean(nameMsg);
    if (nameMsg) name.setError(nameMsg);
    const emailMsg = emailProblem(val(email));
    if (emailMsg) { email.setError(emailMsg); bad = true; }
    const secret = val(password);
    const passwordMsg = passwordProblem(secret, minimum);
    if (passwordMsg) { password.setError(passwordMsg); bad = true; }
    if (bad) return;
    try {
      if (isSignup) {
        await publicApi('POST', '/auth/register', { email: val(email).trim(), password: secret, display_name: displayName, timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || '' });
        checkInboxView(root, val(email).trim());
        return;
      }
      setTokens(await publicApi('POST', '/auth/login', { email: val(email).trim(), password: secret, device_name: DEVICE_NAME }));
      go(ROUTES.home);
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        let shown = false;
        for (const [k, msg] of Object.entries(err.fields)) if (fields[k]) { fields[k].setError(sentence(msg)); shown = true; }
        if (!shown) showFormError(errorText(err));
      } else if (err.code === 'invalid_credentials') showFormError('That email and password don’t match. Try again?');
      else if (err.code === 'account_locked') showFormError('Too many tries. This account is resting for an hour. You can reset your password.');
      else showFormError(errorText(err));
    }
  }

  const seg = h('div', { class: 'seg', attrs: { role: 'group', 'aria-label': 'Sign in or create an account' } },
    h('button', { type: 'button', text: 'Sign in', attrs: { 'aria-pressed': String(!isSignup) }, onclick: () => go(ROUTES.signin) }),
    h('button', { type: 'button', text: 'Create account', attrs: { 'aria-pressed': String(isSignup) }, onclick: () => go(ROUTES.signup) }));

  mount(root, h('div', { class: 'page narrow' },
    h('header', { class: 'topbar' }, brand()),
    h('main', { class: 'auth-wrap' },
      h('div', { class: 'card auth-card' },
        h('div', { class: 'auth-emoji' }, emoji(isSignup ? '🏡' : '👋')),
        h('h1', { text: isSignup ? 'Start your family' : 'Welcome back!' }),
        h('p', { class: 'sub', text: isSignup ? 'You’ll be the grown-up in charge. Add your kids next.' : 'Sign in to see your family’s quests.' }),
        seg,
        form,
        !isSignup && h('p', { class: 'auth-foot' }, h('a', { href: ROUTES.forgot, text: 'Forgot your password?' }))))));
  (isSignup ? name : email).querySelector('input').focus();
  if (isSignup) loadPasswordMinimum(password).then((value) => { minimum = value; });
}

// emailProblem says what is wrong with an email address the user typed, or
// '' when it looks usable (the server has the final word).
function emailProblem(value) {
  const v = value.trim();
  if (!v) return 'Please enter your email.';
  if (!/^[^\s@]+@[^\s@]+$/.test(v)) return 'That doesn’t look like an email address.';
  return '';
}

const sentence = (s) => (s ? s.charAt(0).toUpperCase() + s.slice(1) + (/[.!?]$/.test(s) ? '' : '.') : '');

function checkInboxView(root, address) {
  mount(root, h('div', { class: 'page narrow' },
    h('header', { class: 'topbar' }, brand()),
    h('main', { class: 'auth-wrap' },
      h('div', { class: 'card auth-card center' },
        h('div', { class: 'mailbox' }, emoji('📬')),
        h('h1', { text: 'Check your inbox!' }),
        h('p', { class: 'muted' }, 'We sent a link to ', h('strong', { text: address }), '. Tap it to finish setting up, then come back and sign in.'),
        h('a', { class: 'btn btn-big btn-block btn-grape', href: ROUTES.signin, text: 'Go to sign in' })))));
}

// ── Forgot password ───────────────────────────────────────────────────────
export function forgotView(root) {
  const email = field('Email', input({ type: 'email', autocomplete: 'email', inputMode: 'email', required: true }));
  const note = h('div', { class: 'form-note hidden', attrs: { role: 'status' } });
  const submit = h('button', { class: 'btn btn-big btn-block btn-grape', type: 'submit', text: 'Send me a reset link' });
  const form = h('form', { class: 'stack', noValidate: true, onsubmit: (e) => { e.preventDefault(); busy(submit, send); } }, note, email, submit);
  async function send() {
    email.setError('');
    note.classList.add('hidden');
    const emailMsg = emailProblem(email.querySelector('input').value);
    if (emailMsg) { email.setError(emailMsg); return; }
    try {
      await publicApi('POST', '/auth/forgot-password', { email: email.querySelector('input').value.trim() });
      note.textContent = 'If that email has an account, a reset link is on its way. 📨';
      note.classList.remove('hidden');
    } catch (err) {
      email.setError(errorText(err));
    }
  }
  mount(root, h('div', { class: 'page narrow' },
    h('header', { class: 'topbar' }, brand()),
    h('main', { class: 'auth-wrap' },
      h('div', { class: 'card auth-card' },
        h('div', { class: 'auth-emoji' }, emoji('🔑')),
        h('h1', { text: 'Forgot your password?' }),
        h('p', { class: 'sub', text: 'No worries, it happens to everyone.' }),
        form,
        h('p', { class: 'auth-foot' }, h('a', { href: ROUTES.signin, text: 'Back to sign in' }))))));
  email.querySelector('input').focus();
}

// ── Verify email (signed in, not verified yet) ────────────────────────────
export function verifyView(root, { onVerified, onSignOut }) {
  const resend = h('button', { class: 'btn btn-soft btn-block', type: 'button', text: 'Send the email again' });
  resend.addEventListener('click', () => busy(resend, async () => {
    try {
      await api('POST', '/me/resend-verification');
      toast('Sent! Check your inbox. 📨', 'good');
    } catch (err) { toast(errorText(err), 'error'); }
  }));
  const done = h('button', { class: 'btn btn-big btn-block btn-grape', type: 'button', text: 'I’ve verified my email' });
  done.addEventListener('click', () => busy(done, async () => {
    try {
      const me = await api('GET', '/me');
      session.user = me;
      if (me.email_verified) onVerified();
      else toast('Not yet! Tap the link in the email first.', 'error');
    } catch (err) { toast(errorText(err), 'error'); }
  }));
  mount(root, h('div', { class: 'page narrow' },
    h('header', { class: 'topbar' }, brand()),
    h('main', { class: 'auth-wrap' },
      h('div', { class: 'card auth-card center' },
        h('div', { class: 'mailbox' }, emoji('💌')),
        h('h1', { text: 'One tiny step left' }),
        h('p', { class: 'muted' }, 'Verify ', h('strong', { text: session.user?.email || 'your email' }), ' using the link we sent you, then tap below.'),
        done, resend,
        h('p', { class: 'auth-foot' }, h('button', { class: 'link-btn', type: 'button', text: 'Sign out', onclick: onSignOut }))))));
}

// ── Emailed links ─────────────────────────────────────────────────────────
// app.js takes the token out of the address bar before these run, so a
// reload lands here with no token and gets the "ask for a new link" card.

// verifyLinkView spends an emailed verification token, which also signs the
// grown-up in on this device. Resolves true once signed in.
export async function verifyLinkView(root, token) {
  if (!token) { linkTroubleView(root, 'verify'); return false; }
  mount(root, linkPage('💌', 'Checking your link…', h('p', { class: 'muted center', text: 'Just a moment.' })));
  try {
    setTokens(await publicApi('POST', '/auth/verify-email', { token, device_name: DEVICE_NAME }));
  } catch (err) {
    linkTroubleView(root, 'verify', err);
    return false;
  }
  toast('Email verified! Welcome to QuestParty. 🎉', 'good');
  return true;
}

// resetView sets a new password with an emailed reset token. The server signs
// out every device, so this one forgets its session too.
export function resetView(root, token) {
  if (!token) { linkTroubleView(root, 'reset'); return; }
  const formError = h('div', { class: 'form-error hidden', attrs: { role: 'alert' } });
  const password = field('New password', input({ name: 'password', type: 'password', autocomplete: 'new-password', required: true }), serverMinimum);
  let minimum;
  const submit = h('button', { class: 'btn btn-big btn-block btn-grape', type: 'submit', text: 'Save my new password' });
  const form = h('form', { class: 'stack', novalidate: true, onsubmit: (e) => { e.preventDefault(); busy(submit, send); } }, formError, password, submit);
  async function send() {
    formError.classList.add('hidden');
    password.setError('');
    const secret = password.querySelector('input').value;
    const passwordMsg = passwordProblem(secret, minimum);
    if (passwordMsg) { password.setError(passwordMsg); return; }
    try {
      await publicApi('POST', '/auth/reset-password', { token, password: secret });
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) password.setError(sentence(err.fields.password || errorText(err)));
      else if (err instanceof ApiError && err.status === 400) linkTroubleView(root, 'reset', err);
      else { formError.textContent = errorText(err); formError.classList.remove('hidden'); }
      return;
    }
    clearTokens();
    toast('Password changed! Sign in with your new one. 🔐', 'good');
    go(ROUTES.signin);
  }
  mount(root, linkPage('🔑', 'Choose a new password', h('p', { class: 'sub', text: 'Pick something you’ll remember. This signs you out everywhere else.' }), form));
  password.querySelector('input').focus();
  loadPasswordMinimum(password).then((value) => { minimum = value; });
}

// linkTroubleView explains a missing, used or expired emailed link. A refused
// token is a 400; anything else (say, no connection) shows its own message.
function linkTroubleView(root, kind, err) {
  const refused = !err || (err instanceof ApiError && err.status === 400);
  const why = refused
    ? (kind === 'verify'
      ? 'It may have expired or already been used. Sign in, and if your email still needs checking you can send yourself a fresh link.'
      : 'Reset links work once and expire after a while. Ask for a new one and we’ll email it right over.')
    : errorText(err);
  const action = kind === 'verify'
    ? h('a', { class: 'btn btn-big btn-block btn-grape', href: ROUTES.signin, text: 'Go to sign in' })
    : h('a', { class: 'btn btn-big btn-block btn-grape', href: ROUTES.forgot, text: 'Send me a new link' });
  mount(root, linkPage('🙈', refused ? 'That link didn’t work' : 'We couldn’t check your link', h('p', { class: 'muted center', text: why }), action));
}

function linkPage(icon, title, ...body) {
  return h('div', { class: 'page narrow' },
    h('header', { class: 'topbar' }, brand()),
    h('main', { class: 'auth-wrap' },
      h('div', { class: 'card auth-card' },
        h('div', { class: 'auth-emoji' }, emoji(icon)),
        h('h1', { text: title }),
        ...body)));
}

export async function signOut() {
  try { await api('POST', '/auth/logout'); } catch { /* signing out anyway */ }
  clearTokens();
}
