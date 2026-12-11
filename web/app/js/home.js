import { ApiError, api } from './api.js';
import { emoji, h, mount } from './dom.js';
import { avatar, brand, empty, errorText, look, pinPad, toast } from './ui.js';
import { plural } from './util.js';
import { store } from './store.js';
import { go, grownupsRoute, memberRoute } from './nav.js';

// unlockMember checks a member in: with their PIN pad when they have one, or
// straight through when not. Resolves true once the PIN is in the store.
export async function unlockMember(member) {
  const verify = async (pin) => {
    try {
      await api('POST', `/households/${store.household.id}/family-members/${member.id}/verify`, { pin });
      store.memberPins.set(member.id, pin);
      return true;
    } catch (err) {
      if (err instanceof ApiError && err.code === 'wrong_pin') return 'Hmm, that’s not it. Try again!';
      throw err;
    }
  };
  if (!member.has_pin) {
    try { return await verify(''); } catch (err) { toast(errorText(err), 'error'); return false; }
  }
  const l = look(member);
  const pin = await pinPad({
    title: `Hi ${member.name}!`,
    subtitle: 'Type your secret code',
    hero: avatar(member, 'l', 'wiggle'),
    theme: `theme-${l.color}`,
    check: verify,
  });
  return pin !== null;
}

export function homeView(root) {
  // Back on the picker, nobody is checked in any more: the next kid needs
  // their own PIN, and the grown-ups area locks again.
  store.memberPins.clear();
  store.adminPin = null;

  const members = store.members;
  const open = async (m, tile) => {
    tile.classList.add('picked');
    if (await unlockMember(m)) go(memberRoute(m.id));
    tile.classList.remove('picked');
  };
  const tiles = members.map((m, i) => {
    const tile = h('button', { class: 'member-tile', type: 'button', attrs: { 'aria-label': `${m.name}, ${plural(m.points, 'star')}${m.has_pin ? ', has a secret code' : ''}` } },
      m.has_pin && h('span', { class: 'lock', text: '🔒', attrs: { 'aria-hidden': 'true' } }),
      avatar(m, 'l', i % 2 ? '' : 'wiggle'),
      h('span', { class: 'name', text: m.name }),
      h('span', { class: 'stars' }, emoji('⭐'), String(m.points)));
    tile.addEventListener('click', () => open(m, tile));
    tile.style.animationDelay = `${i * 70}ms`;
    return tile;
  });

  mount(root, h('div', { class: 'page' },
    h('header', { class: 'topbar' }, brand(), h('span', { class: 'spacer' }),
      h('a', { class: 'btn btn-soft btn-small', href: grownupsRoute() }, emoji('🔐'), 'Grown-ups')),
    h('main', {},
      h('div', { class: 'picker-head' },
        h('h1', { text: members.length ? 'Who’s ready for a quest?' : 'Welcome to QuestParty!' }),
        h('p', { text: members.length ? 'Tap your picture to jump in.' : store.household?.name || '' })),
      members.length
        ? h('div', { class: 'picker-grid' }, tiles)
        : h('div', { class: 'page narrow' }, empty('🐣', 'No family members yet', 'Add your kids in the grown-ups area and they’ll show up right here.',
          h('a', { class: 'btn btn-grape', href: grownupsRoute('family'), text: 'Add your family' }))),
      h('div', { class: 'grownup-door' },
        h('p', { class: 'small faint center', text: store.household?.name || '' })))));
}
