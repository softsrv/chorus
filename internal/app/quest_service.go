package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/softsrv/chorus/internal/db"
)

// MaxPageSize caps list endpoints so a single request can't pull an unbounded
// number of rows.
const MaxPageSize = 100

// NumberField is a numeric request field as it arrived: absent (Set false),
// present but not an integer (Invalid true), or an integer Value. Carrying the
// bad case to the service lets one validation error list every bad field.
type NumberField struct {
	Value   int64
	Set     bool
	Invalid bool
}

// QuestInput is the editable part of a household quest. An absent Points
// means 0 and an absent RepeatDays means 1 (daily). Shareable says whether
// the holder may share the quest with other members; TeamworkBonus is what
// each member of a shared completion earns on top of their split. An absent
// TeamworkBonus means 0, and a bonus above 0 needs Shareable. An absent
// StreakBonus is 0 (no streak bonus) on Create; on Update an absent
// StreakBonus keeps the stored one. MinAge and MaxAge are the quest's
// inclusive age limits; an absent one is no limit on that side, on Create
// and on Update alike (Update replaces the whole range). EventStartDate and
// EventEndDate make a special event quest: a start alone is that one day, an
// end without a start is refused, and neither is a normal quest. On Create
// an absent date is the same as null; on Update, when neither key was sent
// the stored dates are kept, and when either was sent the pair is replaced
// (an absent one then counts as null). ForMember restricts the quest to one
// family member of the household, who is then the only member who can accept
// it or be scheduled for it; absent or null is anyone, on Create and on Update
// alike. A quest that is just for one member can't be shareable.
type QuestInput struct {
	Name          string
	Points        NumberField
	RepeatDays    NumberField
	Notes         string
	Shareable     bool
	TeamworkBonus NumberField
	StreakBonus   NumberField
	MinAge        NumberField
	MaxAge        NumberField

	EventStartDate DateField
	EventEndDate   DateField

	ForMember IDField
}

// IDField is an id request field as it arrived: absent or null (Set false),
// present but not a UUID string (Invalid true), or a Value.
type IDField struct {
	Value   uuid.UUID
	Set     bool
	Invalid bool
}

// DateField is a date request field as it arrived: absent (Present false),
// null (Present and Null), not a string (Present and Invalid), or a Value to
// parse as YYYY-MM-DD. Carrying the bad case to the service lets one
// validation error list every bad field.
type DateField struct {
	Value   string
	Present bool
	Null    bool
	Invalid bool
}

// QuestPage narrows List to one page.
type QuestPage struct {
	Limit  int
	Offset int
}

// QuestService manages a household's quests and reads the global quest
// library. Any household member may read the household's quests; only the
// administrator (behind the admin PIN once one is set) may change them.
type QuestService struct {
	q    *db.Queries
	pool pgxBeginner
}

// NewQuestService constructs a QuestService. pool runs the approval
// transaction that completes a quest and credits its points together.
func NewQuestService(q *db.Queries, pool pgxBeginner) *QuestService {
	return &QuestService{q: q, pool: pool}
}

// QuestView is a household quest with awaiting_approval: whether one of its
// completions is waiting for the administrator. Participants lists every
// member on a shared quest, earliest first (the holder included); it is
// empty for a quest that is not shared. IneligibleMemberIDs lists the
// household's members whose birthday puts them outside the quest's age range
// today (quest_age_eligible, the rule Accept and Share apply); it is empty
// for a quest with no limits and never holds a member without a birthday.
// EventState is 'none' for a normal quest, else 'before', 'open' or 'ended'
// for a special event quest's household-local window, and EventDone says an
// event quest has been completed (a completion still pending counts; the
// caller shows AwaitingApproval ahead of it). Both come from
// GetHouseholdQuestView / ListHouseholdQuests, the one SQL owner of the
// window rule (quest_event_state); no Go code restates it. Word is today's
// word on a Word of the Day quest (addWords), nil on any other quest and on
// one whose kid has no word today.
type QuestView struct {
	db.HouseholdQuest
	AwaitingApproval    bool
	Participants        []uuid.UUID
	IneligibleMemberIDs []uuid.UUID
	EventState          string
	EventDone           bool
	Word                *Word
}

// Shared reports whether more than one member is on the quest.
func (v QuestView) Shared() bool { return len(v.Participants) > 1 }

// Available reports whether the quest is in the pool at now: QuestAvailable,
// and an event quest also inside its window (EventState is not 'before' or
// 'ended') and not done. A held quest is never available.
func (v QuestView) Available(now time.Time) bool {
	if v.EventState == "before" || v.EventState == "ended" || v.EventDone {
		return false
	}
	return QuestAvailable(v.HouseholdQuest, now)
}

// Completion is one time a member marked a chore done. Status is pending,
// approved, rejected or cancelled; ApprovedAt is set only when approved.
// MemberID is the member who marked it done. When that member is removed
// while a shared completion is pending, MemberID moves to the earliest
// remaining recorded member, so the completion stays listed and approvable.
// It is nil only on a completion from before quest sharing whose member was
// removed (the key is ON DELETE SET NULL). MemberIDs, set on an approval,
// lists every member the completion credited, earliest first.
type Completion struct {
	ID         uuid.UUID
	QuestID    uuid.UUID
	MemberID   *uuid.UUID
	MemberIDs  []uuid.UUID
	DoneAt     time.Time
	ApprovedAt *time.Time
	Status     string
}

// PendingCompletion is a completion waiting for approval, with the chore's
// name, current points and teamwork bonus, the member who marked it done
// (MemberID, MemberName) and every member it covers. Members is never empty:
// a completion that is not shared lists its one member. Points and
// TeamworkBonus are the quest's set values; each member's Award and
// TeamworkBonus are those values as approval would pay that member (the
// split, rounded up, then scaled by their age). Word is the word
// a Word of the Day completion was marked done with, else nil.
type PendingCompletion struct {
	ID            uuid.UUID
	QuestID       uuid.UUID
	QuestName     string
	Points        int32
	TeamworkBonus int32
	MemberID      uuid.UUID
	MemberName    string
	DoneAt        time.Time
	Word          *string
	Members       []PendingMember
}

// PendingMember is one member of a pending completion and what approval
// would credit them, scaled by their age: Award is their split and
// TeamworkBonus what is paid on top (0 unless the completion is shared).
type PendingMember struct {
	MemberID      uuid.UUID
	Name          string
	Award         int32
	TeamworkBonus int32
}

// splitPoints is each member's share of points among n members, rounded up.
func splitPoints(points int32, n int) int32 {
	if n <= 1 {
		return points
	}
	return int32((int64(points) + int64(n) - 1) / int64(n))
}

// releaseMemberQuests takes a member who is leaving the household off every
// quest and every completion waiting for approval. It is the one place that
// clears or moves a quest's holder when a member goes; qtx is the caller's
// transaction, which already holds the member's row lock (member first, then
// quests and completions, the order the quest actions and Approve use), so the
// release commits or rolls back with the removal. No points move.
//
// Only the member's own part goes: their participant and completion-member
// rows. A shared quest they held passes to the earliest remaining
// participant and is released only when nobody is left; a shared completion
// they marked done passes to the earliest remaining recorded member, stays
// listed and is paid at approval as the remaining n. A quest or completion
// that was theirs alone is released or cancelled as before, and a quest
// resting on a cooldown that a cancelled completion started is available
// again right away, as on reject; every other cooldown stays. A cancelled
// completion records actorID, the user removing the member, as its status_by.
//
// Each ReleaseMemberQuests and CancelMemberPendingCompletions statement counts
// the members left on a quest or completion from its own snapshot, so the
// quests and the completions are locked first, each in a statement of its own
// (id order). A share, abandon or mark-done of the same quest takes that
// quest's row lock, and a removal of another member on the same completion
// takes that completion's lock. Either one commits before the lock is granted
// and is then in the snapshot, or it waits until this removal commits. A
// statement that read its members before such a commit would drop the
// holder's participant row and leave a new member's behind.
func releaseMemberQuests(ctx context.Context, qtx *db.Queries, actorID, householdID, memberID uuid.UUID) error {
	if _, err := qtx.LockMemberQuests(ctx, db.LockMemberQuestsParams{HouseholdID: householdID, MemberID: memberID}); err != nil {
		return fmt.Errorf("lock member quests: %w", err)
	}
	if err := qtx.ReleaseMemberQuests(ctx, db.ReleaseMemberQuestsParams{HouseholdID: householdID, MemberID: memberID}); err != nil {
		return fmt.Errorf("release member quests: %w", err)
	}
	if _, err := qtx.LockMemberPendingCompletions(ctx, db.LockMemberPendingCompletionsParams{HouseholdID: householdID, MemberID: memberID}); err != nil {
		return fmt.Errorf("lock member completions: %w", err)
	}
	if err := qtx.CancelMemberPendingCompletions(ctx, db.CancelMemberPendingCompletionsParams{HouseholdID: householdID, MemberID: memberID, StatusBy: actorID}); err != nil {
		return fmt.Errorf("cancel member completions: %w", err)
	}
	return nil
}

// view returns a quest just read or written as every route shows it: the
// quest is re-read through GetHouseholdQuestView, the same SQL as List, so
// awaiting_approval, participants, event_state and event_done are never built
// from a bare row. A quest that is gone is ErrNotFound.
func (s *QuestService) view(ctx context.Context, quest db.HouseholdQuest) (QuestView, error) {
	row, err := s.q.GetHouseholdQuestView(ctx, db.GetHouseholdQuestViewParams{HouseholdID: quest.HouseholdID, ID: quest.ID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return QuestView{}, ErrNotFound
		}
		return QuestView{}, fmt.Errorf("read quest: %w", err)
	}
	v := []QuestView{viewOfGetRow(row)}
	if err := decorate(ctx, s.q, quest.HouseholdID, v); err != nil {
		return QuestView{}, err
	}
	return v[0], nil
}

// viewOfGetRow and viewOfListRow are the only places a GetHouseholdQuestView
// or ListHouseholdQuests row becomes a QuestView.
func viewOfGetRow(r db.GetHouseholdQuestViewRow) QuestView {
	return QuestView{HouseholdQuest: r.HouseholdQuest, AwaitingApproval: r.AwaitingApproval, Participants: r.Participants, EventState: r.EventState, EventDone: r.EventDone}
}

func viewOfListRow(r db.ListHouseholdQuestsRow) QuestView {
	return QuestView{HouseholdQuest: r.HouseholdQuest, AwaitingApproval: r.AwaitingApproval, Participants: r.Participants, EventState: r.EventState, EventDone: r.EventDone}
}

// decorate adds what a quest row alone does not say to every view: the
// members its age range leaves out (addIneligible) and a Word of the Day
// quest's word today (addWords).
func decorate(ctx context.Context, q *db.Queries, householdID uuid.UUID, views []QuestView) error {
	if err := addIneligible(ctx, q, householdID, views); err != nil {
		return err
	}
	return addWords(ctx, q, householdID, views)
}

// addIneligible fills each view's IneligibleMemberIDs from one household-
// scoped query over the views' quests that have an age limit; a quest with no
// limits has none, so it is not asked about.
func addIneligible(ctx context.Context, q *db.Queries, householdID uuid.UUID, views []QuestView) error {
	var ids []uuid.UUID
	for _, v := range views {
		if v.MinAge.Valid || v.MaxAge.Valid {
			ids = append(ids, v.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := q.ListIneligibleMemberIDs(ctx, db.ListIneligibleMemberIDsParams{HouseholdID: householdID, QuestIds: ids})
	if err != nil {
		return fmt.Errorf("list ineligible members: %w", err)
	}
	byQuest := make(map[uuid.UUID][]uuid.UUID, len(ids))
	for _, r := range rows {
		byQuest[r.QuestID] = append(byQuest[r.QuestID], r.MemberID)
	}
	for i := range views {
		views[i].IneligibleMemberIDs = byQuest[views[i].ID]
	}
	return nil
}

// List returns up to p.Limit quests of the household, and whether more remain
// after them.
func (s *QuestService) List(ctx context.Context, userID, householdID uuid.UUID, p QuestPage) ([]QuestView, bool, error) {
	if _, err := getHousehold(ctx, s.q, userID, householdID); err != nil {
		return nil, false, err
	}
	catchUp(ctx, s.q, s.pool, householdID)
	var v validator
	if p.Limit < 1 || p.Limit > MaxPageSize {
		v.fail("limit", fmt.Sprintf("must be between 1 and %d", MaxPageSize))
	}
	if p.Offset < 0 {
		v.fail("offset", "must not be negative")
	} else if p.Offset > math.MaxInt32-MaxPageSize {
		v.fail("offset", "is too large")
	}
	if err := v.err(); err != nil {
		return nil, false, err
	}
	// Fetch one extra row to learn whether another page exists.
	rows, err := s.q.ListHouseholdQuests(ctx, db.ListHouseholdQuestsParams{
		HouseholdID: householdID,
		RowLimit:    int32(p.Limit + 1),
		RowOffset:   int32(p.Offset),
	})
	if err != nil {
		return nil, false, fmt.Errorf("list quests: %w", err)
	}
	quests := make([]QuestView, len(rows))
	for i, r := range rows {
		quests[i] = viewOfListRow(r)
	}
	if len(quests) > p.Limit {
		quests = quests[:p.Limit]
		if err := decorate(ctx, s.q, householdID, quests); err != nil {
			return nil, false, err
		}
		return quests, true, nil
	}
	if err := decorate(ctx, s.q, householdID, quests); err != nil {
		return nil, false, err
	}
	return quests, false, nil
}

// Get returns one quest of the household.
func (s *QuestService) Get(ctx context.Context, userID, householdID, questID uuid.UUID) (QuestView, error) {
	if _, err := getHousehold(ctx, s.q, userID, householdID); err != nil {
		return QuestView{}, err
	}
	catchUp(ctx, s.q, s.pool, householdID)
	row, err := notFoundIfNoRows(s.q.GetHouseholdQuestView(ctx, db.GetHouseholdQuestViewParams{HouseholdID: householdID, ID: questID}))
	if err != nil {
		return QuestView{}, err
	}
	v := []QuestView{viewOfGetRow(row)}
	if err := decorate(ctx, s.q, householdID, v); err != nil {
		return QuestView{}, err
	}
	return v[0], nil
}

// Create adds a quest to the household.
func (s *QuestService) Create(ctx context.Context, userID, householdID uuid.UUID, in QuestInput, adminPin string) (QuestView, error) {
	h, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin)
	if err != nil {
		return QuestView{}, err
	}
	today, err := householdToday(h, time.Now())
	if err != nil {
		return QuestView{}, err
	}
	v, err := validateQuest(in, today, nil)
	if err != nil {
		return QuestView{}, err
	}
	if v.forMember != nil {
		if _, err := s.q.GetFamilyMember(ctx, db.GetFamilyMemberParams{HouseholdID: householdID, ID: *v.forMember}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return QuestView{}, errForMemberUnknown()
			}
			return QuestView{}, fmt.Errorf("get for member: %w", err)
		}
	}
	return s.insert(ctx, householdID, nil, v)
}

// errForMemberUnknown refuses a for_member_id that is not a member of this
// household (or of any): the same answer either way, so no id is probed.
func errForMemberUnknown() error {
	var v validator
	v.fail("for_member_id", "is not a member of this household")
	return v.err()
}

// Update replaces a quest's editable fields. An omitted StreakBonus keeps
// the quest's stored streak bonus instead of resetting it to 0, so an older
// client or a form that leaves the field blank never wipes it; every other
// omitted field is cleared to its default as on Create. A body with neither
// event date key keeps the stored dates; the event rules (repeat_days 1,
// streak_bonus 0) are then checked against them. When the dates change, only
// the new end must be today or later (household timezone), and a quest that
// has schedules cannot become an event quest (422 on event_start_date).
//
// A ForMember that is not a member of this household is a 422 on
// for_member_id, and so is one on a quest that has schedules for any other
// member (remove those first). Making a quest just for one member returns a
// hold that member could not have taken to the pool first (another member's,
// or a shared one): no completion is recorded and no points move. A hold by
// that member alone is kept. A Word of the Day quest is ErrWordOfTheDayQuest:
// it changes only through SetWordOfTheDay.
func (s *QuestService) Update(ctx context.Context, userID, householdID, questID uuid.UUID, in QuestInput, adminPin string) (QuestView, error) {
	h, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin)
	if err != nil {
		return QuestView{}, err
	}
	today, err := householdToday(h, time.Now())
	if err != nil {
		return QuestView{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QuestView{}, fmt.Errorf("begin tx: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	qtx := s.q.WithTx(tx)
	// The household row first, the lock QuestScheduleService.Schedule and the
	// rollover take before anything else (the existing order: household,
	// members, quest), so turning a quest into an event quest and scheduling
	// it serialize before either reads the other's state: the loser sees the
	// winner's committed row and gets the 422 field error.
	if _, err := notFoundIfNoRows(qtx.LockHouseholdForRollover(ctx, householdID)); err != nil {
		return QuestView{}, err
	}
	// The for member's row next (household, members, quest), so a removal
	// of that member cannot commit between this check and the write: the
	// write's foreign-key check would otherwise wait on the removal's member
	// lock while the removal waits on this quest's row.
	forMemberMissing := false
	if in.ForMember.Set && !in.ForMember.Invalid {
		if _, err := qtx.LockFamilyMember(ctx, db.LockFamilyMemberParams{HouseholdID: householdID, ID: in.ForMember.Value}); err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				return QuestView{}, fmt.Errorf("lock for member: %w", err)
			}
			forMemberMissing = true
		}
	}
	// The quest's row lock next, in a statement of its own, so the
	// pending-completion test inside UpdateHouseholdQuest sees a mark-done
	// that committed while the lock waited: an edit of the dates can never
	// reopen a quest whose completion is pending.
	if _, err := notFoundIfNoRows(qtx.LockHouseholdQuest(ctx, db.LockHouseholdQuestParams{HouseholdID: householdID, ID: questID})); err != nil {
		return QuestView{}, err
	}
	existing, err := notFoundIfNoRows(qtx.GetHouseholdQuest(ctx, db.GetHouseholdQuestParams{HouseholdID: householdID, ID: questID}))
	if err != nil {
		return QuestView{}, err
	}
	if existing.WordOfTheDay {
		return QuestView{}, ErrWordOfTheDayQuest
	}
	v, err := validateQuest(in, today, &existing)
	if err != nil {
		return QuestView{}, err
	}
	if forMemberMissing {
		return QuestView{}, errForMemberUnknown()
	}
	if v.forMember != nil {
		n, err := qtx.CountQuestSchedulesForOtherMembers(ctx, db.CountQuestSchedulesForOtherMembersParams{
			HouseholdID: householdID, QuestID: questID, MemberID: *v.forMember,
		})
		if err != nil {
			return QuestView{}, fmt.Errorf("count quest schedules: %w", err)
		}
		if n > 0 {
			var sv validator
			sv.fail("for_member_id", "has schedules for other family members; remove them first")
			return QuestView{}, sv.err()
		}
		if _, err := qtx.ReleaseQuestNotForMember(ctx, db.ReleaseQuestNotForMemberParams{
			HouseholdID: householdID, ID: questID, MemberID: *v.forMember,
		}); err != nil {
			return QuestView{}, fmt.Errorf("release quest not for member: %w", err)
		}
	}
	if v.eventStart.Valid && !existing.EventStartDate.Valid {
		n, err := qtx.CountQuestSchedules(ctx, db.CountQuestSchedulesParams{HouseholdID: householdID, QuestID: questID})
		if err != nil {
			return QuestView{}, fmt.Errorf("count quest schedules: %w", err)
		}
		if n > 0 {
			var sv validator
			sv.fail("event_start_date", "can't be set on a quest that has schedules; remove its schedules first")
			return QuestView{}, sv.err()
		}
	}
	quest, err := notFoundIfNoRows(qtx.UpdateHouseholdQuest(ctx, db.UpdateHouseholdQuestParams{
		HouseholdID:    householdID,
		ID:             questID,
		Name:           v.name,
		Points:         v.points,
		RepeatDays:     v.repeatDays,
		Notes:          v.notes,
		Shareable:      v.shareable,
		TeamworkBonus:  v.teamworkBonus,
		StreakBonus:    v.streakBonus,
		MinAge:         v.minAge,
		MaxAge:         v.maxAge,
		EventStartDate: v.eventStart,
		EventEndDate:   v.eventEnd,
		ForMemberID:    v.forMember,
	}))
	if err != nil {
		return QuestView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return QuestView{}, fmt.Errorf("commit: %w", err)
	}
	return s.view(ctx, quest)
}

// householdToday is the household-local calendar date at now as a UTC-midnight
// time, the form scheduleDate and the event dates are compared in.
func householdToday(h Household, now time.Time) (time.Time, error) {
	loc, err := time.LoadLocation(h.Timezone)
	if err != nil {
		return time.Time{}, fmt.Errorf("load household timezone %q: %w", h.Timezone, err)
	}
	local := now.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC), nil
}

// Delete removes a quest from the household.
func (s *QuestService) Delete(ctx context.Context, userID, householdID, questID uuid.UUID, adminPin string) error {
	if _, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin); err != nil {
		return err
	}
	n, err := s.q.DeleteHouseholdQuest(ctx, db.DeleteHouseholdQuestParams{HouseholdID: householdID, ID: questID})
	if err != nil {
		return fmt.Errorf("delete quest: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CopyFromLibrary adds a copy of a library quest to the household. The copy
// carries the library's name, points, days, notes and streak bonus and
// remembers its library_id; editing it later never changes the library. The
// library has no age limits, so the copy is all ages, and it is for anyone
// (no for_member_id): library quests are never restricted to a member.
func (s *QuestService) CopyFromLibrary(ctx context.Context, userID, householdID, libraryID uuid.UUID, adminPin string) (QuestView, error) {
	if _, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin); err != nil {
		return QuestView{}, err
	}
	item, err := notFoundIfNoRows(s.q.GetQuestLibraryItem(ctx, libraryID))
	if err != nil {
		return QuestView{}, err
	}
	return s.insert(ctx, householdID, &item.ID, validQuest{
		name: item.Name, points: item.Points, repeatDays: item.RepeatDays, notes: item.Notes,
		streakBonus: item.StreakBonus,
	})
}

// MemberAction names the family member taking a quest action and the PIN
// that proves it. PIN is empty when the member has none.
type MemberAction struct {
	MemberID uuid.UUID
	PIN      string
}

// QuestAvailable reports whether a quest is in the pool: nobody holds it and
// its available_at has arrived. available_at is the local midnight in the
// household's timezone repeat_days days after the day it was last marked
// done, whether or not that completion has been approved yet; a quest never
// marked done has none.
func QuestAvailable(q db.HouseholdQuest, now time.Time) bool {
	return q.ClaimedBy == nil && (!q.AvailableAt.Valid || !q.AvailableAt.Time.After(now))
}

// Accept assigns an available quest to the acting member. The member must
// belong to the household and prove themselves with their PIN. A quest that
// another member holds, or that is waiting out its repeat days, gives
// ErrQuestTaken; of two concurrent accepts exactly one succeeds. An
// available quest whose age range leaves the member out (quest_age_eligible,
// checked in ClaimQuest's own statement) gives ErrAgeRestricted, writes
// nothing and stays in the pool. A quest that is just for another member
// gives ErrNotForMember, whether or not it is available, and writes nothing.
func (s *QuestService) Accept(ctx context.Context, userID, householdID, questID uuid.UUID, act MemberAction) (QuestView, error) {
	if err := s.verifyActingMember(ctx, userID, householdID, act); err != nil {
		return QuestView{}, err
	}
	// A hold left over from yesterday is released first, so it never reads
	// as quest_taken.
	catchUp(ctx, s.q, s.pool, householdID)
	// The member row is locked before the quest row, the order
	// FamilyService.Remove uses, so a concurrent removal cannot deadlock.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QuestView{}, fmt.Errorf("begin tx: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	qtx := s.q.WithTx(tx)
	if _, err := notFoundIfNoRows(qtx.LockFamilyMember(ctx, db.LockFamilyMemberParams{HouseholdID: householdID, ID: act.MemberID})); err != nil {
		return QuestView{}, err
	}
	quest, err := qtx.ClaimQuest(ctx, db.ClaimQuestParams{HouseholdID: householdID, ID: questID, MemberID: &act.MemberID})
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return QuestView{}, fmt.Errorf("commit: %w", err)
		}
		return s.view(ctx, quest)
	}
	if isForeignKeyViolation(err) {
		return QuestView{}, ErrNotFound
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return QuestView{}, fmt.Errorf("claim quest: %w", err)
	}
	// No row: the quest is not in this household, it is not available, or
	// the member is outside its age range.
	// Read through GetHouseholdQuestView for the window's state: an event
	// quest outside its window, or one already done, is taken, never age
	// restricted.
	existing, err := notFoundIfNoRows(qtx.GetHouseholdQuestView(ctx, db.GetHouseholdQuestViewParams{HouseholdID: householdID, ID: questID}))
	if err != nil {
		return QuestView{}, err
	}
	if fm := existing.HouseholdQuest.ForMemberID; fm != nil && *fm != act.MemberID {
		return QuestView{}, ErrNotForMember
	}
	inWindow := (existing.EventState == "none" || existing.EventState == "open") && !existing.EventDone
	if inWindow && QuestAvailable(existing.HouseholdQuest, time.Now()) && (existing.HouseholdQuest.MinAge.Valid || existing.HouseholdQuest.MaxAge.Valid) {
		// The same household-scoped rule ClaimQuest applied, asked of this
		// one quest: a member it lists is out of range.
		rows, err := qtx.ListIneligibleMemberIDs(ctx, db.ListIneligibleMemberIDsParams{HouseholdID: householdID, QuestIds: []uuid.UUID{questID}})
		if err != nil {
			return QuestView{}, fmt.Errorf("list ineligible members: %w", err)
		}
		for _, r := range rows {
			if r.MemberID == act.MemberID {
				return QuestView{}, ErrAgeRestricted
			}
		}
	}
	return QuestView{}, ErrQuestTaken
}

// Abandon takes the acting member off a quest they hold or are on. A quest
// that was theirs alone goes back in the pool for everyone. On a shared
// quest only their part goes: the holder of record passes to the earliest
// remaining participant, and once one member is left the quest is no longer
// shared (approval then pays that member the full points and no bonus). A
// member not on the quest, or a quest not in this household, is ErrNotFound
// and changes nothing.
//
// Every member row on the quest is locked first, in id order, then the
// quest (member first, the order FamilyService.Remove uses): handing the
// quest to another member checks that member's row, which must not wait on
// a concurrent removal that already waits on this quest.
func (s *QuestService) Abandon(ctx context.Context, userID, householdID, questID uuid.UUID, act MemberAction) (QuestView, error) {
	if err := s.verifyActingMember(ctx, userID, householdID, act); err != nil {
		return QuestView{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QuestView{}, fmt.Errorf("begin tx: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	qtx := s.q.WithTx(tx)
	if err := lockQuestMembers(ctx, qtx, householdID, questID, act.MemberID); err != nil {
		return QuestView{}, err
	}
	quest, err := notFoundIfNoRows(qtx.AbandonQuest(ctx, db.AbandonQuestParams{HouseholdID: householdID, ID: questID, MemberID: act.MemberID}))
	if err != nil {
		return QuestView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return QuestView{}, fmt.Errorf("commit: %w", err)
	}
	return s.view(ctx, quest)
}

// Share adds target to the acting member's shareable quest, so both hold it.
// Both members prove themselves with their own PIN, as on accept: a wrong
// PIN for the acting member is ErrWrongPIN, one for the target is
// ErrWrongTargetPIN (also ErrWrongPIN). The quest is checked before the
// target's PIN so a wrong target PIN is only reported on a share that would
// otherwise succeed. A quest that is not in this household, not shareable or
// not held by the acting member, and a target that is not a member of this
// household, are ErrNotFound. A hold whose claim day has ended
// (claim_expires_at at or before the database's now, even before the expiry
// sweep has released it) is not held: ErrNotFound, checked before the
// target's PIN and before the already-participant and age checks. Sharing
// with oneself or with a member already on the quest is
// ErrAlreadyParticipant. A target outside the quest's age range is
// ErrAgeRestricted. Nothing changes on any error. The first share
// records the holder as a participant too.
func (s *QuestService) Share(ctx context.Context, userID, householdID, questID uuid.UUID, act, target MemberAction) (QuestView, error) {
	if err := s.verifyActingMember(ctx, userID, householdID, act); err != nil {
		return QuestView{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QuestView{}, fmt.Errorf("begin tx: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	qtx := s.q.WithTx(tx)
	// Both member rows are locked before the quest row, in id order, the
	// order FamilyService.Remove and the other quest actions use (member
	// first), so neither a concurrent removal nor a crossed share deadlocks.
	for _, id := range memberLockOrder(act.MemberID, target.MemberID) {
		if _, err := notFoundIfNoRows(qtx.LockFamilyMember(ctx, db.LockFamilyMemberParams{HouseholdID: householdID, ID: id})); err != nil {
			return QuestView{}, err
		}
	}
	quest, err := notFoundIfNoRows(qtx.GetHouseholdQuest(ctx, db.GetHouseholdQuestParams{HouseholdID: householdID, ID: questID}))
	if err != nil {
		return QuestView{}, err
	}
	held, err := heldForShare(ctx, qtx, quest, act.MemberID)
	if err != nil {
		return QuestView{}, err
	}
	if !held {
		return QuestView{}, ErrNotFound
	}
	if _, err := VerifyMemberPin(ctx, qtx, householdID, target.MemberID, target.PIN); err != nil {
		if errors.Is(err, ErrWrongPIN) {
			return QuestView{}, ErrWrongTargetPIN
		}
		return QuestView{}, err
	}
	added, err := qtx.ShareQuest(ctx, db.ShareQuestParams{
		HouseholdID: householdID, ID: questID, MemberID: act.MemberID, TargetMemberID: target.MemberID,
	})
	if err != nil {
		return QuestView{}, fmt.Errorf("share quest: %w", err)
	}
	if len(added) == 0 {
		// Nothing written: either the quest is not one the actor may share,
		// or the target is the actor or already on it, or the target is
		// outside the quest's age range. The quest is read again first: a
		// mark-done, abandon or expiry sweep that committed after the read
		// above leaves it not held, which is ErrNotFound like any quest the
		// actor does not hold, never a target error.
		again, err := notFoundIfNoRows(qtx.GetHouseholdQuest(ctx, db.GetHouseholdQuestParams{HouseholdID: householdID, ID: questID}))
		if err != nil {
			return QuestView{}, err
		}
		if held, err := heldForShare(ctx, qtx, again, act.MemberID); err != nil {
			return QuestView{}, err
		} else if !held {
			return QuestView{}, ErrNotFound
		}
		if target.MemberID == act.MemberID {
			return QuestView{}, ErrAlreadyParticipant
		}
		participants, err := qtx.ListQuestParticipants(ctx, db.ListQuestParticipantsParams{
			HouseholdID: householdID,
			QuestID:     questID,
		})
		if err != nil {
			return QuestView{}, fmt.Errorf("list quest participants: %w", err)
		}
		for _, p := range participants {
			if p == target.MemberID {
				return QuestView{}, ErrAlreadyParticipant
			}
		}
		eligible, err := qtx.QuestMemberAgeEligible(ctx, db.QuestMemberAgeEligibleParams{
			HouseholdID: householdID,
			MemberID:    target.MemberID,
			QuestID:     questID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return QuestView{}, ErrNotFound
		case err != nil:
			return QuestView{}, fmt.Errorf("check age eligibility: %w", err)
		case !eligible:
			return QuestView{}, ErrAgeRestricted
		}
		return QuestView{}, ErrAlreadyParticipant
	}
	if err := tx.Commit(ctx); err != nil {
		return QuestView{}, fmt.Errorf("commit: %w", err)
	}
	return s.view(ctx, quest)
}

// heldForShare reports whether quest is one member may share: shareable,
// held by them, and not past its claim deadline. The deadline is judged by
// the database's clock in this transaction (QuestClaimLapsed), the clock
// ShareQuest, MarkQuestDone and the expiry sweep judge it by, so a hold whose
// day has ended counts as not held even before the sweep has released it.
func heldForShare(ctx context.Context, qtx *db.Queries, quest db.HouseholdQuest, memberID uuid.UUID) (bool, error) {
	if !quest.Shareable || quest.ClaimedBy == nil || *quest.ClaimedBy != memberID {
		return false, nil
	}
	if !quest.ClaimExpiresAt.Valid {
		// A hold always carries a deadline (the household_quests CHECK and
		// trigger); one without is never treated as open-ended.
		return false, nil
	}
	lapsed, err := notFoundIfNoRows(qtx.QuestClaimLapsed(ctx, db.QuestClaimLapsedParams{HouseholdID: quest.HouseholdID, ID: quest.ID}))
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !lapsed, nil
}

// lockQuestMembers locks, in ascending id order, the acting member and every
// member on the quest (its holder and participants), so a statement that
// records them all on a completion takes no member lock after the quest row.
// The set is read without a lock and re-read under the locks; a share that
// slipped in between adds a member, and the locks are taken again in order
// on a fresh pass (a bounded number of times). The acting member removed
// meanwhile is ErrNotFound; another member removed meanwhile is skipped.
//
// Once the members are locked, the quest row is locked too, in a statement
// of its own (LockHouseholdQuest). The caller's next statement then reads the
// quest's participants in a snapshot taken after that lock was granted, so a
// share, abandon or mark-done of the same quest that committed while it
// waited is seen, and none can commit under it. Counting the members left in
// the same statement that first waits on the quest row would read them as
// they stood before such a commit. A quest not in this household locks
// nothing; the caller's statement then matches no row.
func lockQuestMembers(ctx context.Context, qtx *db.Queries, householdID, questID, actor uuid.UUID) error {
	locked := map[uuid.UUID]bool{}
	for range 3 {
		want, err := questMemberIDs(ctx, qtx, householdID, questID, actor)
		if err != nil {
			return err
		}
		missing := false
		for _, id := range want {
			if !locked[id] {
				missing = true
			}
		}
		if !missing {
			if _, err := qtx.LockHouseholdQuest(ctx, db.LockHouseholdQuestParams{HouseholdID: householdID, ID: questID}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("lock quest: %w", err)
			}
			return nil
		}
		for _, id := range want {
			if locked[id] {
				continue
			}
			if _, err := notFoundIfNoRows(qtx.LockFamilyMember(ctx, db.LockFamilyMemberParams{HouseholdID: householdID, ID: id})); err != nil {
				if errors.Is(err, ErrNotFound) && id != actor {
					continue
				}
				// The acting member was removed between the PIN check and the lock.
				return err
			}
			locked[id] = true
		}
	}
	return fmt.Errorf("lock members of quest %s: set kept changing", questID)
}

// questMemberIDs is the actor, the quest's holder and its participants,
// distinct and in ascending id order. A quest not in the household yields
// the actor alone (the mark-done statement then matches nothing).
func questMemberIDs(ctx context.Context, qtx *db.Queries, householdID, questID, actor uuid.UUID) ([]uuid.UUID, error) {
	ids := []uuid.UUID{actor}
	quest, err := qtx.GetHouseholdQuest(ctx, db.GetHouseholdQuestParams{HouseholdID: householdID, ID: questID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ids, nil
	case err != nil:
		return nil, fmt.Errorf("get quest: %w", err)
	}
	if quest.ClaimedBy != nil {
		ids = append(ids, *quest.ClaimedBy)
	}
	participants, err := qtx.ListQuestParticipants(ctx, db.ListQuestParticipantsParams{HouseholdID: householdID, QuestID: questID})
	if err != nil {
		return nil, fmt.Errorf("list quest participants: %w", err)
	}
	ids = append(ids, participants...)
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return slices.Compact(ids), nil
}

// memberLockOrder returns the distinct member ids in ascending order, the
// order a transaction locking several member rows takes them in.
func memberLockOrder(a, b uuid.UUID) []uuid.UUID {
	switch c := bytes.Compare(a[:], b[:]); {
	case c == 0:
		return []uuid.UUID{a}
	case c < 0:
		return []uuid.UUID{a, b}
	default:
		return []uuid.UUID{b, a}
	}
}

// MarkDone records that the acting member finished their quest: its holder,
// or any member on it when it is shared. In one transaction it locks the
// row of every member on the quest, then in one statement inserts one
// pending completion (marker, mark-done time now) covering every member on
// the quest, clears the quest's participants, releases it and starts its
// cooldown from now: the quest comes back at local midnight in the
// household's timezone, repeat_days days after today, whether or not the
// administrator has approved by then. No points move until approval. A quest
// the member is not on, a quest whose claim day has ended (claim_expires_at
// at or before now, even before the expiry sweep has released it), or a
// member removed meanwhile, is ErrNotFound: no completion, no streak step.
//
// The member locks come first, in id order, because FamilyService.Remove
// takes a member's lock before it releases that member's quests and
// completions; taking the quest row first would deadlock against a
// concurrent removal of any member on the quest.
func (s *QuestService) MarkDone(ctx context.Context, userID, householdID, questID uuid.UUID, act MemberAction) (QuestView, error) {
	if err := s.verifyActingMember(ctx, userID, householdID, act); err != nil {
		return QuestView{}, err
	}
	completionID, err := uuid.NewV7()
	if err != nil {
		return QuestView{}, fmt.Errorf("new completion id: %w", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QuestView{}, fmt.Errorf("begin tx: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	qtx := s.q.WithTx(tx)

	if err := lockQuestMembers(ctx, qtx, householdID, questID, act.MemberID); err != nil {
		return QuestView{}, err
	}
	row, err := notFoundIfNoRows(qtx.MarkQuestDone(ctx, db.MarkQuestDoneParams{
		HouseholdID: householdID, ID: questID, MemberID: act.MemberID, CompletionID: completionID,
	}))
	if isForeignKeyViolation(err) {
		return QuestView{}, ErrNotFound
	}
	if err != nil {
		return QuestView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return QuestView{}, fmt.Errorf("commit: %w", err)
	}
	return s.view(ctx, db.HouseholdQuest(row))
}

// verifyActingMember checks the user belongs to the household and that the
// acting member is one of its family members, proven by their PIN.
func (s *QuestService) verifyActingMember(ctx context.Context, userID, householdID uuid.UUID, act MemberAction) error {
	if _, err := getHousehold(ctx, s.q, userID, householdID); err != nil {
		return err
	}
	_, err := VerifyMemberPin(ctx, s.q, householdID, act.MemberID, act.PIN)
	return err
}

// ListLibrary returns the global quest library. It holds no household data,
// so any signed-in user may read it.
func (s *QuestService) ListLibrary(ctx context.Context) ([]db.QuestLibrary, error) {
	items, err := s.q.ListQuestLibrary(ctx)
	if err != nil {
		return nil, fmt.Errorf("list quest library: %w", err)
	}
	return items, nil
}

// insert creates a quest and returns it through view, as every route shows
// it; a new quest has no completions, so it is never awaiting approval.
func (s *QuestService) insert(ctx context.Context, householdID uuid.UUID, libraryID *uuid.UUID, v validQuest) (QuestView, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return QuestView{}, fmt.Errorf("generate quest id: %w", err)
	}
	quest, err := s.q.CreateHouseholdQuest(ctx, db.CreateHouseholdQuestParams{
		ID:             id,
		HouseholdID:    householdID,
		LibraryID:      libraryID,
		Name:           v.name,
		Points:         v.points,
		RepeatDays:     v.repeatDays,
		Notes:          v.notes,
		Shareable:      v.shareable,
		TeamworkBonus:  v.teamworkBonus,
		StreakBonus:    v.streakBonus,
		MinAge:         v.minAge,
		MaxAge:         v.maxAge,
		EventStartDate: v.eventStart,
		EventEndDate:   v.eventEnd,
		ForMemberID:    v.forMember,
	})
	if v.forMember != nil && isForeignKeyViolation(err) {
		// The member was removed after Create checked it.
		return QuestView{}, errForMemberUnknown()
	}
	if err != nil {
		return QuestView{}, fmt.Errorf("create quest: %w", err)
	}
	return s.view(ctx, quest)
}

// notFoundIfNoRows maps pgx.ErrNoRows to ErrNotFound for single-row queries.
func notFoundIfNoRows[T any](v T, err error) (T, error) {
	if err != nil {
		var zero T
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, ErrNotFound
		}
		return zero, err
	}
	return v, nil
}

// isForeignKeyViolation reports whether err is a Postgres foreign-key violation (SQLSTATE 23503).
func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
