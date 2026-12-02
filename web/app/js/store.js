// The app's mutable state and its few per-device preferences.
//
// PINs live only in memory: never in storage, the URL or a cookie. A reload
// asks for them again. The only things kept in localStorage are each member's
// chosen buddy and color (a per-device nicety) and the refresh token (api.js).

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

export const lookPrefs = {
  get(memberId) { return readLooks()[memberId] || null; },
  set(memberId, look) {
    const all = readLooks();
    all[memberId] = { buddy: look.buddy, color: look.color };
    try { localStorage.setItem(LOOK_KEY, JSON.stringify(all)); } catch { /* storage disabled */ }
  },
};
