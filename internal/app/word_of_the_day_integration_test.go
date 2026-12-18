//go:build integration

package app_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/softsrv/chorus/internal/app"
)

func (f *ageRangeFixture) setWordOfTheDay(in app.WordOfTheDayInput) (app.WordOfTheDaySettings, error) {
	f.t.Helper()
	return f.quests.SetWordOfTheDay(f.ctx, f.admin, f.h, in, "")
}

// wordQuests returns the household's quests that are Word of the Day
// quests, keyed by their kid.
func (f *ageRangeFixture) wordQuests() map[uuid.UUID]app.QuestView {
	f.t.Helper()
	views, _, err := f.quests.List(f.ctx, f.admin, f.h, app.QuestPage{Limit: 100})
	if err != nil {
		f.t.Fatalf("list quests: %v", err)
	}
	out := map[uuid.UUID]app.QuestView{}
	for _, v := range views {
		if v.WordOfTheDay {
			out[*v.ForMemberID] = v
		}
	}
	return out
}

// wordAges is the ages a vocabulary word is tagged with.
func (f *ageRangeFixture) wordAges(word string) []int32 {
	f.t.Helper()
	var ages []int32
	if err := f.pool.QueryRow(f.ctx, `SELECT ages FROM vocabulary_words WHERE word = $1`, word).Scan(&ages); err != nil {
		f.t.Fatalf("read ages of %q: %v", word, err)
	}
	return ages
}

func TestIntegration_WordOfTheDay_EnableGivesEachKidAQuestAndAWordForTheirAge(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-enable")
	sam := f.member(f.h, "Sam", 7)
	alex := f.member(f.h, "Alex", 13)
	f.member(f.h, "Robin", 9) // not picked

	got, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{alex, sam, sam}, Points: num(4), StreakBonus: num(2)})
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if !got.Enabled || got.Points != 4 || got.StreakBonus != 2 || len(got.MemberIDs) != 2 ||
		!slices.Contains(got.MemberIDs, sam) || !slices.Contains(got.MemberIDs, alex) {
		t.Fatalf("settings = %+v, want enabled for Sam and Alex, 4 points, 2 streak", got)
	}
	read, err := f.quests.WordOfTheDay(f.ctx, f.admin, f.h, "")
	if err != nil || !slices.Equal(read.MemberIDs, got.MemberIDs) || read.Points != 4 {
		t.Fatalf("read settings = %+v, %v; want what was saved", read, err)
	}

	quests := f.wordQuests()
	if len(quests) != 2 {
		t.Fatalf("word quests = %d, want 2 (one per picked kid)", len(quests))
	}
	for id, age := range map[uuid.UUID]int32{sam: 7, alex: 13} {
		q := quests[id]
		if q.Name != app.WordOfTheDayName || q.Notes != app.WordOfTheDayNotes || q.RepeatDays != 1 ||
			q.Shareable || q.Points != 4 || q.StreakBonus != 2 {
			t.Fatalf("%s's quest = %+v, want a daily, unshared Word of the Day quest", f.nameByID[id], q.HouseholdQuest)
		}
		if q.Word == nil || q.Word.Word == "" || q.Word.Definition == "" || q.Word.PartOfSpeech == "" {
			t.Fatalf("%s's word = %+v, want a word", f.nameByID[id], q.Word)
		}
		if ages := f.wordAges(q.Word.Word); !slices.Contains(ages, age) {
			t.Fatalf("%s (age %d) got %q tagged %v", f.nameByID[id], age, q.Word.Word, ages)
		}
		// Get shows the same word as List.
		one, err := f.quests.Get(f.ctx, f.admin, f.h, q.ID)
		if err != nil || one.Word == nil || one.Word.Word != q.Word.Word {
			t.Fatalf("get %s's quest word = %+v, %v; want %q", f.nameByID[id], one.Word, err, q.Word.Word)
		}
	}

	// An ordinary quest has no word.
	plain := f.quest("Dishes", nil, nil, false)
	if plain.WordOfTheDay || plain.Word != nil {
		t.Fatalf("plain quest word_of_the_day=%v word=%+v, want none", plain.WordOfTheDay, plain.Word)
	}
}

func TestIntegration_WordOfTheDay_Validation(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-validate")
	sam := f.member(f.h, "Sam", 8)
	noBday := f.member(f.h, "Kit", -1)

	_, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, Points: num(1)})
	validationField(t, err, "member_ids")

	_, err = f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam, noBday}, Points: num(1)})
	if msg := validationField(t, err, "member_ids"); msg == "" {
		t.Fatal("no message for a kid with no birthday")
	}

	_, err = f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{uuid.New()}, Points: num(1)})
	validationField(t, err, "member_ids")

	_, err = f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam}, Points: app.NumberField{Set: true, Value: -1}, StreakBonus: app.NumberField{Set: true, Invalid: true}})
	validationField(t, err, "points")
	validationField(t, err, "streak_bonus")

	if n := len(f.wordQuests()); n != 0 {
		t.Fatalf("refused saves left %d word quests", n)
	}
}

func TestIntegration_HouseholdIsolation_WordOfTheDay(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-iso")
	sam := f.member(f.h, "Sam", 8)
	other := newAgeRangeFixture(t, "wotd-iso-other")
	stranger := other.member(other.h, "Stranger", 8)

	// A member of another household is refused like an unknown id, and
	// nothing is written in either household.
	_, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam, stranger}, Points: num(1)})
	validationField(t, err, "member_ids")
	if n := len(f.wordQuests()); n != 0 {
		t.Fatalf("refused save left %d word quests", n)
	}
	if _, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam}, Points: num(1)}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// Another household's admin cannot read or change these settings.
	if _, err := other.quests.WordOfTheDay(other.ctx, other.admin, f.h, ""); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("other household's admin reads settings: err = %v, want ErrNotFound", err)
	}
	if _, err := other.quests.SetWordOfTheDay(other.ctx, other.admin, f.h, app.WordOfTheDayInput{}, ""); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("other household's admin saves settings: err = %v, want ErrNotFound", err)
	}
	if n := len(f.wordQuests()); n != 1 {
		t.Fatalf("after the outsider's attempts: %d word quests, want 1", n)
	}
	// Turning it off in the other household leaves this one alone.
	if _, err := other.setWordOfTheDay(app.WordOfTheDayInput{Enabled: false}); err != nil {
		t.Fatalf("turn off other household: %v", err)
	}
	if n := len(f.wordQuests()); n != 1 {
		t.Fatalf("other household's off removed this one's quests: %d left", n)
	}
}

func TestIntegration_WordOfTheDay_ChangeKeepsKeptKidsQuestAndOffRemovesAll(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-change")
	sam := f.member(f.h, "Sam", 6)
	alex := f.member(f.h, "Alex", 10)
	robin := f.member(f.h, "Robin", 15)

	if _, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam, alex}, Points: num(3)}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	before := f.wordQuests()
	if err := f.accept(before[sam].ID, sam); err != nil {
		t.Fatalf("Sam accepts: %v", err)
	}

	if _, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam, robin}, Points: num(6), StreakBonus: num(1)}); err != nil {
		t.Fatalf("change: %v", err)
	}
	after := f.wordQuests()
	if _, ok := after[alex]; ok {
		t.Fatal("Alex was dropped but still has a word quest")
	}
	if after[sam].ID != before[sam].ID || after[sam].ClaimedBy == nil || *after[sam].ClaimedBy != sam {
		t.Fatalf("Sam's quest = %+v, want the same quest, still held by Sam", after[sam].HouseholdQuest)
	}
	if after[sam].Points != 6 || after[robin].Points != 6 || after[robin].StreakBonus != 1 {
		t.Fatalf("points sam=%d robin=%d streak=%d, want 6, 6, 1", after[sam].Points, after[robin].Points, after[robin].StreakBonus)
	}

	off, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: false})
	if err != nil {
		t.Fatalf("turn off: %v", err)
	}
	if off.Enabled || len(off.MemberIDs) != 0 || len(f.wordQuests()) != 0 {
		t.Fatalf("after off: settings %+v, %d word quests; want off and none", off, len(f.wordQuests()))
	}
}

func TestIntegration_WordOfTheDay_QuestIsNotEditableAsAQuest(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-edit")
	sam := f.member(f.h, "Sam", 9)
	if _, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam}, Points: num(2)}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	q := f.wordQuests()[sam]
	_, err := f.quests.Update(f.ctx, f.admin, f.h, q.ID, app.QuestInput{Name: "Renamed", Points: num(100)}, "")
	if !errors.Is(err, app.ErrWordOfTheDayQuest) {
		t.Fatalf("update: err = %v, want ErrWordOfTheDayQuest", err)
	}
	if got := f.stored(q.ID); got.Name != app.WordOfTheDayName || got.Points != 2 {
		t.Fatalf("refused update wrote name=%q points=%d", got.Name, got.Points)
	}
}

func TestIntegration_WordOfTheDay_DoneCopiesTodaysWordForApproval(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-done")
	sam := f.member(f.h, "Sam", 11)
	if _, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam}, Points: num(5)}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	q := f.wordQuests()[sam]
	if err := f.accept(q.ID, sam); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := f.quests.MarkDone(f.ctx, f.admin, f.h, q.ID, app.MemberAction{MemberID: sam}); err != nil {
		t.Fatalf("mark done: %v", err)
	}
	pending, err := f.quests.ListPending(f.ctx, f.admin, f.h, "")
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v; want one", pending, err)
	}
	if pending[0].Word == nil || *pending[0].Word != q.Word.Word {
		t.Fatalf("pending word = %v, want %q", pending[0].Word, q.Word.Word)
	}

	// An ordinary quest's completion has no word.
	plain := f.quest("Dishes", nil, nil, false)
	if err := f.accept(plain.ID, sam); err != nil {
		t.Fatalf("accept plain: %v", err)
	}
	if _, err := f.quests.MarkDone(f.ctx, f.admin, f.h, plain.ID, app.MemberAction{MemberID: sam}); err != nil {
		t.Fatalf("mark plain done: %v", err)
	}
	pending, err = f.quests.ListPending(f.ctx, f.admin, f.h, "")
	if err != nil || len(pending) != 2 || pending[1].Word != nil {
		t.Fatalf("pending = %+v, %v; want the plain completion with no word", pending, err)
	}
}

func TestIntegration_WordOfTheDay_BirthdayCannotBeClearedWhileOn(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-bday")
	sam := f.member(f.h, "Sam", 8)
	if _, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam}, Points: num(1)}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	_, err := f.family.SetBirthday(f.ctx, f.admin, f.h, sam, nil, "")
	validationField(t, err, "birthday")

	// Changing it is fine; clearing it is fine once Word of the Day is off.
	newDay := "2015-06-01"
	if _, err := f.family.SetBirthday(f.ctx, f.admin, f.h, sam, &newDay, ""); err != nil {
		t.Fatalf("change birthday: %v", err)
	}
	if _, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: false}); err != nil {
		t.Fatalf("turn off: %v", err)
	}
	if _, err := f.family.SetBirthday(f.ctx, f.admin, f.h, sam, nil, ""); err != nil {
		t.Fatalf("clear birthday after off: %v", err)
	}
}

func TestIntegration_WordOfTheDay_RemovingAKidRemovesTheirQuest(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-remove")
	sam := f.member(f.h, "Sam", 8)
	alex := f.member(f.h, "Alex", 8)
	if _, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam, alex}, Points: num(1)}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if err := f.family.Remove(f.ctx, f.admin, f.h, alex, ""); err != nil {
		t.Fatalf("remove Alex: %v", err)
	}
	got, err := f.quests.WordOfTheDay(f.ctx, f.admin, f.h, "")
	if err != nil || !slices.Equal(got.MemberIDs, []uuid.UUID{sam}) {
		t.Fatalf("settings = %+v, %v; want just Sam", got, err)
	}
}

// The SQL picker: a kid sees every word of their age once before any word
// repeats, and the pick depends only on the kid, their birthday and the day.
func TestIntegration_WordOfTheDay_PickerCyclesThroughThePool(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-picker")
	var size int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM vocabulary_words WHERE ages @> ARRAY[9]`).Scan(&size); err != nil {
		t.Fatalf("count pool: %v", err)
	}
	if size < 100 {
		t.Fatalf("age 9 pool = %d words, want at least 100", size)
	}
	kid := uuid.New()
	// Day numbers are days since 2000-01-01; start at a pass boundary so the
	// window is exactly one pass.
	rows, err := f.pool.Query(f.ctx, `
		WITH start AS (SELECT DATE '2000-01-01' + ((DATE '2026-01-01' - DATE '2000-01-01') / $2 + 1) * $2 AS d)
		SELECT word_of_the_day_id($1, DATE '2017-01-01', 'UTC', ((start.d + g)::timestamp + interval '12 hours') AT TIME ZONE 'UTC')
		FROM start, generate_series(0, $2 - 1) g`, kid, size)
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	defer rows.Close()
	seen := map[int32]bool{}
	for rows.Next() {
		var id *int32
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if id == nil {
			t.Fatal("a day picked no word")
		}
		if seen[*id] {
			t.Fatalf("word %d repeated within one pass", *id)
		}
		seen[*id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if len(seen) != size {
		t.Fatalf("one pass showed %d words, want all %d", len(seen), size)
	}
}

// setWordAge stores a member's word age (nil clears it) the way the later
// service does: one column on the member.
func (f *ageRangeFixture) setWordAge(memberID uuid.UUID, wordAge *int32) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, `UPDATE family_members SET word_age = $1 WHERE id = $2`, wordAge, memberID); err != nil {
		f.t.Fatalf("set word age: %v", err)
	}
}

func i32(n int32) *int32 { return &n }

// The completion copies the word for the word age in force when the kid marks
// the quest done: the word the kid was shown, not the birthday age's.
func TestIntegration_WordOfTheDay_DoneCopiesTheWordForTheWordAgeInForce(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-done-age")
	sam := f.member(f.h, "Sam", 7)
	if _, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam}, Points: num(5)}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	f.setWordAge(sam, i32(10))
	if w := f.wordQuests()[sam].Word; w == nil || !slices.Contains(f.wordAges(w.Word), 10) {
		t.Fatalf("shown word with word age 10 = %+v, want a word tagged 10", w)
	}
	// The word age changes again before the kid is done: the later one rules.
	f.setWordAge(sam, i32(16))
	q := f.wordQuests()[sam]
	if q.Word == nil || !slices.Contains(f.wordAges(q.Word.Word), 16) {
		t.Fatalf("shown word with word age 16 = %+v, want a word tagged 16", q.Word)
	}
	if err := f.accept(q.ID, sam); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := f.quests.MarkDone(f.ctx, f.admin, f.h, q.ID, app.MemberAction{MemberID: sam}); err != nil {
		t.Fatalf("mark done: %v", err)
	}
	pending, err := f.quests.ListPending(f.ctx, f.admin, f.h, "")
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v; want one", pending, err)
	}
	if pending[0].Word == nil || *pending[0].Word != q.Word.Word {
		t.Fatalf("copied word = %v, want the shown %q", pending[0].Word, q.Word.Word)
	}
	if !slices.Contains(f.wordAges(*pending[0].Word), 16) {
		t.Fatalf("copied word %q is not tagged with the word age 16", *pending[0].Word)
	}
}

// pickedAges is the ages of the word the picker returned (nil: no word).
func (f *ageRangeFixture) pickedAges(id *int32) []int32 {
	f.t.Helper()
	if id == nil {
		return nil
	}
	var ages []int32
	if err := f.pool.QueryRow(f.ctx, `SELECT ages FROM vocabulary_words WHERE id = $1`, *id).Scan(&ages); err != nil {
		f.t.Fatalf("read ages of word %d: %v", *id, err)
	}
	return ages
}

// The four-argument picker is what the previous revision calls during a
// deploy: for every real age it still returns a word of the birthday's age,
// whatever word age the member has, and the five-argument picker with a NULL
// word age returns the very same word.
func TestIntegration_WordOfTheDay_FourArgumentPickerKeepsTheBirthdayAge(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-overlap")
	for age := int32(5); age <= 18; age++ {
		m := f.member(f.h, fmt.Sprintf("Kid%d", age), int(age))
		other := age%14 + 5 // a different word age, 5 to 18
		f.setWordAge(m, i32(other))
		var bday pgtype.Date
		if err := f.pool.QueryRow(f.ctx, `SELECT birthday FROM family_members WHERE id = $1`, m).Scan(&bday); err != nil {
			t.Fatalf("read birthday: %v", err)
		}
		var four, five, withAge *int32
		if err := f.pool.QueryRow(f.ctx, `
			SELECT word_of_the_day_id($1, $2, $3, NOW()),
			       word_of_the_day_id($1, $2, NULL::int, $3, NOW()),
			       word_of_the_day_id($1, $2, $4::int, $3, NOW())`, m, bday, f.tz, other).Scan(&four, &five, &withAge); err != nil {
			t.Fatalf("age %d: pick: %v", age, err)
		}
		if four == nil || !slices.Contains(f.pickedAges(four), age) {
			t.Fatalf("age %d (word age %d set): four-argument word tagged %v, want a word tagged %d", age, other, f.pickedAges(four), age)
		}
		if five == nil || *five != *four {
			t.Fatalf("age %d: five-argument NULL word age = %v, want the four-argument %d", age, five, *four)
		}
		if withAge == nil || !slices.Contains(f.pickedAges(withAge), other) {
			t.Fatalf("age %d: five-argument with word age %d tagged %v", age, other, f.pickedAges(withAge))
		}
	}
}

// Over many days the two overloads agree whenever the word age is NULL, and a
// word age stands in for a missing birthday; with neither there is no word.
func TestIntegration_WordOfTheDay_WordAgeOverloadAgreesWithTheOldPickerAndStandsInForABirthday(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-overload")
	kid := uuid.New()
	var differ, picked int
	if err := f.pool.QueryRow(f.ctx, `
		SELECT count(*) FILTER (WHERE a IS DISTINCT FROM b), count(a)
		FROM (
			SELECT word_of_the_day_id($1, DATE '2016-03-10', 'UTC', t) AS a,
			       word_of_the_day_id($1, DATE '2016-03-10', NULL::int, 'UTC', t) AS b
			FROM generate_series(TIMESTAMPTZ '2026-01-01 12:00+00', TIMESTAMPTZ '2026-12-31 12:00+00', interval '1 day') t
		) s`, kid).Scan(&differ, &picked); err != nil {
		t.Fatalf("compare: %v", err)
	}
	if differ != 0 || picked != 365 {
		t.Fatalf("overloads differ on %d days, picked a word on %d of 365", differ, picked)
	}

	var noBirthday, neither *int32
	if err := f.pool.QueryRow(f.ctx, `
		SELECT word_of_the_day_id($1, NULL::date, 12, 'UTC', NOW()),
		       word_of_the_day_id($1, NULL::date, NULL::int, 'UTC', NOW())`, kid).Scan(&noBirthday, &neither); err != nil {
		t.Fatalf("no birthday: %v", err)
	}
	if noBirthday == nil || !slices.Contains(f.pickedAges(noBirthday), 12) {
		t.Fatalf("word age 12 and no birthday: word tagged %v, want one tagged 12", f.pickedAges(noBirthday))
	}
	if neither != nil {
		t.Fatalf("no birthday and no word age got word %d, want none", *neither)
	}
}
