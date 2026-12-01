import { ApiError, DEVICE_NAME, api, clearTokens, publicApi, session, setTokens } from './api.js';
import { busy, emoji, field, h, input, mount } from './dom.js';
import { brand, errorText, toast } from './ui.js';
import { go } from './nav.js';

// ── Landing ───────────────────────────────────────────────────────────────
export function landingView(root) {
  const hero = document.getElementById('tpl-hero').content.cloneNode(true);
  const feature = (cls, icon, title, text) => h('div', { class: `card feature ${cls}` }, emoji(icon), h('h3', { text: title }), h('p', { text }));
  mount(root, h('div', { class: 'page' },
    h('header', { class: 'topbar' }, brand(), h('span', { class: 'spacer' }),
      h('a', { class: 'btn btn-soft btn-small', href: '#/signin', text: 'Sign in' })),
    h('main', { class: 'stack-l' },
      h('section', { class: 'landing' },
        h('div', { class: 'landing-copy' },
          h('span', { class: 'eyebrow' }, emoji('✨'), 'Chores, but make it a game'),
          h('h1', {}, 'Turn chores into ', h('span', { class: 'hl', text: 'quests' }), ' your kids actually want to do.'),
          h('p', { class: 'lede', text: 'Chorus gives every kid their own colorful page of quests to pick, stars to earn and rewards to save up for, while you keep the grown-up controls.' }),
          h('div', { class: 'cta-row' },
            h('a', { class: 'btn btn-big btn-coral', href: '#/signup' }, 'Start your family', emoji('🚀')),
            h('a', { class: 'btn btn-big btn-soft', href: '#/signin', text: 'I have an account' }))),
        h('div', { class: 'hero' }, hero)),
      h('section', { class: 'features', attrs: { 'aria-label': 'What Chorus does' } },
        feature('f-1', '🗺️', 'Quests, not nagging', 'Kids pick the quests they want to do today and tap “I did it!” when they’re done.'),
        feature('f-2', '⭐', 'Stars & treasure', 'Every quest earns stars. Save them up for screen time, a trip to the park or pizza night.'),
        feature('f-3', '👨‍👩‍👧', 'Made for little hands', 'Big buttons, friendly words and a secret PIN for each kid on any phone or tablet.'))),
    h('footer', { class: 'footer', text: 'Made with 💜 for busy families · Chorus' })));
}

// ── Sign in / create account ──────────────────────────────────────────────
export function authView(root, mode) {
  const isSignup = mode === 'signup';
  const formError = h('div', { class: 'form-error hidden', attrs: { role: 'alert' } });
  const showFormError = (msg) => { formError.textContent = msg; formError.classList.toggle('hidden', !msg); };

  const name = field('Your name', input({ name: 'display_name', autocomplete: 'name', placeholder: 'e.g. Alex', required: true, maxLength: 100 }));
  const email = field('Email', input({ name: 'email', type: 'email', autocomplete: 'email', inputMode: 'email', placeholder: 'you@example.com', required: true }));
  const password = field('Password', input({ name: 'password', type: 'password', autocomplete: isSignup ? 'new-password' : 'current-password', required: true, minLength: isSignup ? 8 : undefined, maxLength: 72 }), isSignup ? 'At least 8 characters.' : null);
  const fields = { display_name: name, email, password };
  const val = (f) => f.querySelector('input').value;

  const submit = h('button', { class: 'btn btn-big btn-block btn-grape', type: 'submit', text: isSignup ? 'Create my family' : 'Sign in' });
  const form = h('form', { class: 'stack', novalidate: true, onsubmit: (e) => { e.preventDefault(); busy(submit, send); } },
    formError, isSignup && name, email, password, submit);

  async function send() {
    showFormError('');
    Object.values(fields).forEach((f) => f.setError(''));
    try {
      if (isSignup) {
        await publicApi('POST', '/auth/register', { email: val(email).trim(), password: val(password), display_name: val(name).trim() });
        checkInboxView(root, val(email).trim());
        return;
      }
      setTokens(await publicApi('POST', '/auth/login', { email: val(email).trim(), password: val(password), device_name: DEVICE_NAME }));
      go('#/home');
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
    h('button', { type: 'button', text: 'Sign in', attrs: { 'aria-pressed': String(!isSignup) }, onclick: () => go('#/signin') }),
    h('button', { type: 'button', text: 'Create account', attrs: { 'aria-pressed': String(isSignup) }, onclick: () => go('#/signup') }));

  mount(root, h('div', { class: 'page narrow' },
    h('header', { class: 'topbar' }, brand()),
    h('main', { class: 'auth-wrap' },
      h('div', { class: 'card auth-card' },
        h('div', { class: 'auth-emoji' }, emoji(isSignup ? '🏡' : '👋')),
        h('h1', { text: isSignup ? 'Start your family' : 'Welcome back!' }),
        h('p', { class: 'sub', text: isSignup ? 'You’ll be the grown-up in charge. Add your kids next.' : 'Sign in to see your family’s quests.' }),
        seg,
        form,
        !isSignup && h('p', { class: 'auth-foot' }, h('a', { href: '#/forgot', text: 'Forgot your password?' }))))));
  (isSignup ? name : email).querySelector('input').focus();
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
        h('a', { class: 'btn btn-big btn-block btn-grape', href: '#/signin', text: 'Go to sign in' })))));
}

// ── Forgot password ───────────────────────────────────────────────────────
export function forgotView(root) {
  const email = field('Email', input({ type: 'email', autocomplete: 'email', inputMode: 'email', required: true }));
  const note = h('div', { class: 'form-note hidden', attrs: { role: 'status' } });
  const submit = h('button', { class: 'btn btn-big btn-block btn-grape', type: 'submit', text: 'Send me a reset link' });
  const form = h('form', { class: 'stack', novalidate: true, onsubmit: (e) => { e.preventDefault(); busy(submit, send); } }, note, email, submit);
  async function send() {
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
        h('p', { class: 'auth-foot' }, h('a', { href: '#/signin', text: 'Back to sign in' }))))));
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

export async function signOut() {
  try { await api('POST', '/auth/logout'); } catch { /* signing out anyway */ }
  clearTokens();
}
