// The app's mutable state and its few per-device preferences.
//
// PINs live only in memory: never in storage, the URL or a cookie. A reload
// asks for them again. The only things kept in localStorage are the refresh
// token (api.js) and, until it is saved to the member's profile, a buddy and
// color picked on this device before avatars were stored by the API.

const fresh = () => ({
  user: null,
  household: null,
  members: [],
  // memberPins maps a member id to the PIN that member last entered ('' for
  // a member without one). A member page needs its member here.
  memberPins: new Map(),
  // The admin PIN while the Grown-ups area is unlocked.
  adminPin: null,
  adminPinSet: false,
  // The math worksheet tool's last form and problems, so leaving the tab and
  // coming back keeps them (worksheet.js, tools.js).
  worksheet: null,
});

export const store = fresh();

export function resetStore() {
  Object.assign(store, fresh());
}

export const memberById = (id) => store.members.find((m) => m.id === id) || null;

// adminHeaders carries the admin PIN when one is unlocked.
export const adminHeaders = () => (store.adminPin ? { 'X-Admin-PIN': store.adminPin } : {});

// memberBody is the acting-member part of a member action's body.
export const memberBody = (memberId) => ({ member_id: memberId, pin: store.memberPins.get(memberId) ?? '' });

export const memberHeaders = (memberId) => ({ 'X-Member-PIN': store.memberPins.get(memberId) ?? '' });

const LOOK_KEY = 'chorus.app.looks';

function readLooks() {
  try { return JSON.parse(localStorage.getItem(LOOK_KEY) || '{}') || {}; } catch { return {}; }
}

// lookPrefs reads the legacy per-device picks. Nothing writes new ones; a
// pick is dropped once the member saves a look to their profile.
export const lookPrefs = {
  get(memberId) { return readLooks()[memberId] || null; },
  clear(memberId) {
    const all = readLooks();
    if (!(memberId in all)) return;
    delete all[memberId];
    try { localStorage.setItem(LOOK_KEY, JSON.stringify(all)); } catch { /* storage disabled */ }
  },
};
