package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/softsrv/chorus/internal/db"
)

// MemberAction names the family member taking a quest action and the PIN
// that proves it. PIN is empty when the member has none. Word and WordNull are
// read only by MarkDone: Word is the Word of the Day word the kid was shown,
// and WordNull is true when the client said so with an explicit null: the kid
// was shown no word. Both unset is a client that sent no word at all (an
// older one): nothing to compare.
type MemberAction struct {
	MemberID uuid.UUID
	PIN      string
	Word     string
	WordNull bool
}

// wordChanged reports whether a Word of the Day completion would copy a word
// other than the one the kid was shown. shown is the word sent; current is
// the word written on the completion, nil when it has none.
func wordChanged(shown string, current *string) bool {
	if shown == "" {
		return false
	}
	return current == nil || *current != shown
}

// shownWordRefused reports whether a mark done must be refused because the
// completion copied a word other than the one act says the kid was shown. A
// word sent is compared with the word written; an explicit null (WordNull:
// shown no word) is refused when a word was written; a client that sent
// nothing is never refused.
func shownWordRefused(act MemberAction, current *string) bool {
	switch {
	case act.Word != "":
		return wordChanged(act.Word, current)
	case act.WordNull:
		return current != nil
	default:
		return false
	}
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
// A Word of the Day quest marked done with the word the kid was shown
// (act.Word) whose copied word (read back by the completion id) is another
// is ErrWordChanged, and nothing is
// written; with no word sent the copied word is not checked.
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
	if row.WordOfTheDay && (act.Word != "" || act.WordNull) {
		if err := checkShownWord(ctx, qtx, householdID, completionID, act); err != nil {
			return QuestView{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return QuestView{}, fmt.Errorf("commit: %w", err)
	}
	return s.view(ctx, db.HouseholdQuest(row))
}

// checkShownWord reads back, by its id and in the mark-done transaction, the
// word MarkQuestDone copied onto the completion: the word written, not a
// second pick. A word other than the one shown (or none) is ErrWordChanged,
// and the caller's rollback discards the completion.
func checkShownWord(ctx context.Context, qtx *db.Queries, householdID, completionID uuid.UUID, act MemberAction) error {
	copied, err := qtx.GetCompletionWord(ctx, db.GetCompletionWordParams{HouseholdID: householdID, ID: completionID})
	if err != nil {
		return fmt.Errorf("read completion word: %w", err)
	}
	var current *string
	if copied.Valid {
		current = &copied.String
	}
	if shownWordRefused(act, current) {
		return ErrWordChanged
	}
	return nil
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
