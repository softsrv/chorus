package app

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/db"
)

// Word of the Day is an educational tool a grown-up turns on for picked
// kids. Each picked kid gets one quest of their own (word_of_the_day): just
// for them, daily, never shareable, with the points and streak bonus the
// grown-up chose. Its name and notes never change. The word itself is worked
// out whenever the quest is read, from the household-local date and the
// kid's age (the SQL function word_of_the_day_id), so nothing is written per
// household at midnight however many households use it. Marking the quest
// done copies that day's word onto the completion for the grown-up to check.
const (
	WordOfTheDayName  = "Word of the Day"
	WordOfTheDayNotes = "Use this word in a sentence with an adult."

	// Numeric minima for Word of the Day settings.
	MinWordOfTheDayPoints      = 0
	MinWordOfTheDayStreakBonus = 0

	// The word age a grown-up may set for a kid: the ages the vocabulary is
	// tagged with (the word_age column's CHECK holds the same range).
	MinWordOfTheDayAge = 5
	MaxWordOfTheDayAge = 18

	// maxWordOfTheDayMembers bounds one request's member list.
	maxWordOfTheDayMembers = 100
)

// Word is one vocabulary entry as a kid sees it.
type Word struct {
	Word         string
	PartOfSpeech string
	Definition   string
}

// WordOfTheDaySettings is the household's Word of the Day: whether it is on,
// the kids it is on for (ascending id), and the points and streak bonus each
// of their quests carries. Points and StreakBonus are 0 when it is off.
type WordOfTheDaySettings struct {
	Enabled     bool
	MemberIDs   []uuid.UUID
	Points      int32
	StreakBonus int32
}

// WordOfTheDayInput is a full replacement of the settings. With Enabled
// false every Word of the Day quest goes and the rest is ignored. With it
// true MemberIDs must name at least one member of the household, each with a
// birthday or a word age; Points and StreakBonus are whole numbers >= 0 (absent is 0).
type WordOfTheDayInput struct {
	Enabled     bool
	MemberIDs   []uuid.UUID
	Points      NumberField
	StreakBonus NumberField
}

// ValidateWordOfTheDayAge is the one check of a word age: nil (clear it) or a
// whole number from MinWordOfTheDayAge to MaxWordOfTheDayAge, else a
// ValidationError on "word_age".
func ValidateWordOfTheDayAge(age *int32) error {
	if age == nil || (*age >= MinWordOfTheDayAge && *age <= MaxWordOfTheDayAge) {
		return nil
	}
	var v validator
	v.fail("word_age", fmt.Sprintf("must be between %d and %d", MinWordOfTheDayAge, MaxWordOfTheDayAge))
	return v.err()
}

// WordOfTheDay returns the household's Word of the Day settings. Requires
// the administrator, behind the admin PIN once one is set.
func (s *QuestService) WordOfTheDay(ctx context.Context, userID, householdID uuid.UUID, adminPin string) (WordOfTheDaySettings, error) {
	if _, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin); err != nil {
		return WordOfTheDaySettings{}, err
	}
	return readWordOfTheDay(ctx, s.q, householdID)
}

// SetWordOfTheDay replaces the household's Word of the Day settings
// (WordOfTheDayInput) and returns them as stored. Turning it off deletes
// every Word of the Day quest; turning it on, or changing it, creates a
// quest for each newly picked kid, deletes the quests of kids no longer
// picked (as a quest delete does: with their streaks and any completion
// waiting for approval) and sets the points and streak bonus on all of them.
// A kept kid's quest keeps its streak and any hold.
//
// Errors are field errors on member_ids (none picked, too many, someone not
// in the household, or a kid with no birthday and no word age: a kid's age
// picks their words), points and streak_bonus. A kid's word age (FamilyService.SetWordAge)
// stands in for a missing birthday.
//
// It locks the household row first, then the picked members in id order,
// then writes the quests: the order Update and the rollover use (household,
// members, quest). So two saves serialize, and a birthday cleared
// concurrently (FamilyService.SetBirthday takes the member's lock) is either
// seen here or refused there.
func (s *QuestService) SetWordOfTheDay(ctx context.Context, userID, householdID uuid.UUID, in WordOfTheDayInput, adminPin string) (WordOfTheDaySettings, error) {
	if _, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin); err != nil {
		return WordOfTheDaySettings{}, err
	}
	var v validator
	var points, streak int32
	ids := sortedUniqueIDs(in.MemberIDs)
	if in.Enabled {
		points = v.intField("points", in.Points, 0, MinWordOfTheDayPoints)
		streak = v.intField("streak_bonus", in.StreakBonus, 0, MinWordOfTheDayStreakBonus)
		switch {
		case len(ids) == 0:
			v.fail("member_ids", "Pick at least one kid.")
		case len(ids) > maxWordOfTheDayMembers:
			v.fail("member_ids", fmt.Sprintf("can list at most %d family members", maxWordOfTheDayMembers))
		}
	}
	if err := v.err(); err != nil {
		return WordOfTheDaySettings{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return WordOfTheDaySettings{}, fmt.Errorf("begin tx: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	qtx := s.q.WithTx(tx)
	if _, err := notFoundIfNoRows(qtx.LockHouseholdForRollover(ctx, householdID)); err != nil {
		return WordOfTheDaySettings{}, err
	}

	if !in.Enabled {
		ids = []uuid.UUID{}
	} else {
		members, err := qtx.LockWordOfTheDayMembers(ctx, db.LockWordOfTheDayMembersParams{HouseholdID: householdID, MemberIds: ids})
		if err != nil {
			return WordOfTheDaySettings{}, fmt.Errorf("lock members: %w", err)
		}
		if len(members) != len(ids) {
			var mv validator
			mv.fail("member_ids", "includes someone who isn't in this family")
			return WordOfTheDaySettings{}, mv.err()
		}
		var noBirthday []string
		for _, m := range members {
			if !m.Birthday.Valid && !m.WordAge.Valid {
				noBirthday = append(noBirthday, m.Name)
			}
		}
		if len(noBirthday) > 0 {
			slices.Sort(noBirthday)
			var mv validator
			mv.fail("member_ids", fmt.Sprintf("Add a birthday or a Word of the Day age for %s first: a kid's age picks their words.", strings.Join(noBirthday, ", ")))
			return WordOfTheDaySettings{}, mv.err()
		}
	}

	if _, err := qtx.DeleteWordOfTheDayQuestsExcept(ctx, db.DeleteWordOfTheDayQuestsExceptParams{
		HouseholdID: householdID, KeepMemberIds: ids,
	}); err != nil {
		return WordOfTheDaySettings{}, fmt.Errorf("delete word of the day quests: %w", err)
	}
	if in.Enabled {
		existing, err := qtx.ListWordOfTheDayQuests(ctx, householdID)
		if err != nil {
			return WordOfTheDaySettings{}, fmt.Errorf("list word of the day quests: %w", err)
		}
		have := make(map[uuid.UUID]bool, len(existing))
		for _, e := range existing {
			if e.ForMemberID != nil {
				have[*e.ForMemberID] = true
			}
		}
		if _, err := qtx.UpdateWordOfTheDayQuests(ctx, db.UpdateWordOfTheDayQuestsParams{
			HouseholdID: householdID, Points: points, StreakBonus: streak,
		}); err != nil {
			return WordOfTheDaySettings{}, fmt.Errorf("update word of the day quests: %w", err)
		}
		for _, id := range ids {
			if have[id] {
				continue
			}
			questID, err := uuid.NewV7()
			if err != nil {
				return WordOfTheDaySettings{}, fmt.Errorf("generate quest id: %w", err)
			}
			if _, err := qtx.CreateWordOfTheDayQuest(ctx, db.CreateWordOfTheDayQuestParams{
				ID: questID, HouseholdID: householdID, Name: WordOfTheDayName, Notes: WordOfTheDayNotes,
				Points: points, StreakBonus: streak, MemberID: id,
			}); err != nil {
				return WordOfTheDaySettings{}, fmt.Errorf("create word of the day quest: %w", err)
			}
		}
	}
	out, err := readWordOfTheDay(ctx, qtx, householdID)
	if err != nil {
		return WordOfTheDaySettings{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return WordOfTheDaySettings{}, fmt.Errorf("commit: %w", err)
	}
	return out, nil
}

// readWordOfTheDay builds the settings from the household's Word of the Day
// quests. Every quest carries the same points and streak bonus (only
// SetWordOfTheDay writes them), so the first one's are the household's.
func readWordOfTheDay(ctx context.Context, q *db.Queries, householdID uuid.UUID) (WordOfTheDaySettings, error) {
	rows, err := q.ListWordOfTheDayQuests(ctx, householdID)
	if err != nil {
		return WordOfTheDaySettings{}, fmt.Errorf("list word of the day quests: %w", err)
	}
	out := WordOfTheDaySettings{MemberIDs: []uuid.UUID{}}
	for _, r := range rows {
		if r.ForMemberID != nil {
			out.MemberIDs = append(out.MemberIDs, *r.ForMemberID)
		}
	}
	if len(rows) > 0 {
		out.Enabled = true
		out.Points = rows[0].Points
		out.StreakBonus = rows[0].StreakBonus
	}
	out.MemberIDs = sortedUniqueIDs(out.MemberIDs)
	return out, nil
}

// addWords fills each Word of the Day view's Word with its kid's word today,
// from one household-scoped query over those quests; other quests are not
// asked about. A kid with no word today (no birthday and no word age) leaves Word nil.
func addWords(ctx context.Context, q *db.Queries, householdID uuid.UUID, views []QuestView) error {
	var ids []uuid.UUID
	for _, v := range views {
		if v.WordOfTheDay {
			ids = append(ids, v.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := q.ListWordsOfTheDay(ctx, db.ListWordsOfTheDayParams{HouseholdID: householdID, QuestIds: ids})
	if err != nil {
		return fmt.Errorf("list words of the day: %w", err)
	}
	byQuest := make(map[uuid.UUID]*Word, len(rows))
	for _, r := range rows {
		byQuest[r.QuestID] = &Word{Word: r.Word, PartOfSpeech: r.PartOfSpeech, Definition: r.Definition}
	}
	for i := range views {
		views[i].Word = byQuest[views[i].ID]
	}
	return nil
}

// sortedUniqueIDs returns the distinct ids in ascending order, never nil.
func sortedUniqueIDs(ids []uuid.UUID) []uuid.UUID {
	out := append([]uuid.UUID{}, ids...)
	slices.SortFunc(out, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return slices.Compact(out)
}
