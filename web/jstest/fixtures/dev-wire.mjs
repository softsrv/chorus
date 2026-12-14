// Wire-complete defaults for dev-client flow fixtures. Tests override only
// the scenario data; these helpers do not participate in validation.
export const time = '2025-01-01T00:00:00Z';
export const member = (over) => ({ avatar: null, points_percent: 100, created_at: time, updated_at: time, ...over });
export const household = (over) => ({ created_at: time, updated_at: time, ...over });
export const tokens = (over) => ({
  token_type: 'Bearer', access_token_expires_at: '2099-01-01T00:00:00Z', refresh_token_expires_at: '2099-02-01T00:00:00Z',
  ...over, user: { created_at: time, has_password: true, ...over.user },
});
export const questFields = {
  claim_expires_at: null, for_member_id: null, event_start_date: null, event_end_date: null, event_state: 'none',
  event_done: false, member_stars: [], streak_bonus: 0, word: null, word_of_the_day: false,
};
export const pending = (over) => ({
  teamwork_bonus: 0, word: null, ...over,
  members: (over.members ?? []).map((m) => ({ teamwork_bonus: over.teamwork_bonus ?? 0, ...m })),
});
export const completion = (over) => ({ quest_id: 'q1', member_id: 'm-a', done_at: time, ...over });
export const approval = (over) => ({ members: [], streak_bonus: 0, streak_count: 0, combo_bonuses: [], ...over, completion: completion(over.completion) });
export const redemption = (over) => ({ reward_id: null, requested_at: time, decided_at: null, ...over });
export const upcoming = (id, quest_id, quest_name, next_date, repeat) => ({ id, quest_id, quest_name, next_date, repeat, start_date: next_date });
