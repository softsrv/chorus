// The app's mutable state and its few per-device preferences.
//
// PINs live only in memory: never in storage, the URL or a cookie. A reload
// asks for them again. The only thing kept in localStorage is the refresh
// token (api.js). A member's look comes only from their profile (the API's
// `avatar`), so it is the same on every device.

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

// Before avatars were saved to the profile, each device kept its own picks
// under this key. The profile is now the only source, so boot deletes them.
const LEGACY_LOOK_KEY = 'chorus.app.looks';

export function dropLegacyLooks() {
  try { localStorage.removeItem(LEGACY_LOOK_KEY); } catch { /* storage disabled */ }
}
