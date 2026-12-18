//go:build integration

package http_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// TestAPI_WordOfTheDayDoneRefusesAWordTheKidWasNotShown drives mark done on a
// Word of the Day quest through the real router and database (promise 1.2).
// The kid's page reads the quest at word age 10 and the kid accepts it; a
// grown-up then sets word age 16 (the 10 and 16 pools are disjoint: each word
// is tagged with its own age and the next). Done with the word read at 10 is
// 409 word_changed and writes nothing: no completion, the quest still held.
// Done with the word the quest now shows completes, and the completion copies
// exactly that word. An ordinary quest ignores a word sent with done.
func TestAPI_WordOfTheDayDoneRefusesAWordTheKidWasNotShown(t *testing.T) {
	s := newTestServer(t)
	parent := s.signUp("worddoneparent")
	tok := parent.AccessToken
	ctx := context.Background()

	var h struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", tok, map[string]string{"name": "Word done"}, &h)
	hp := "/api/v1/households/" + h.ID.String()
	var kid struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", hp+"/family-members", tok, map[string]string{"name": "Sam"}, &kid)
	memberPath := hp + "/family-members/" + kid.ID.String()
	s.expect(http.StatusOK, "PUT", memberPath+"/birthday", tok, map[string]any{"birthday": "2016-05-01"}, nil)
	s.expect(http.StatusOK, "PUT", memberPath+"/word-age", tok, map[string]any{"word_age": 10}, nil)
	s.expect(http.StatusOK, "PUT", hp+"/word-of-the-day", tok,
		map[string]any{"enabled": true, "member_ids": []uuid.UUID{kid.ID}, "points": 1, "streak_bonus": 0}, nil)

	type questItem struct {
		ID           uuid.UUID `json:"id"`
		WordOfTheDay bool      `json:"word_of_the_day"`
		Word         *struct {
			Word string `json:"word"`
		} `json:"word"`
	}
	wordQuest := func() questItem {
		t.Helper()
		var list struct{ Items []questItem }
		s.expect(http.StatusOK, "GET", hp+"/quests", tok, nil, &list)
		for _, q := range list.Items {
			if q.WordOfTheDay {
				if q.Word == nil {
					t.Fatalf("Word of the Day quest %s has no word", q.ID)
				}
				return q
			}
		}
		t.Fatal("no Word of the Day quest listed")
		return questItem{}
	}
	ages := func(word string) []int32 {
		t.Helper()
		var a []int32
		if err := s.pool.QueryRow(ctx, "SELECT ages FROM vocabulary_words WHERE word = $1", word).Scan(&a); err != nil {
			t.Fatalf("ages of %q: %v", word, err)
		}
		return a
	}
	completions := func(questID uuid.UUID) []string {
		t.Helper()
		rows, err := s.pool.Query(ctx, "SELECT COALESCE(word, '') FROM quest_completions WHERE quest_id = $1", questID)
		if err != nil {
			t.Fatalf("read completions: %v", err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var w string
			if err := rows.Scan(&w); err != nil {
				t.Fatalf("scan completion: %v", err)
			}
			out = append(out, w)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("completions: %v", err)
		}
		return out
	}

	// The kid's page reads the quest at word age 10 and accepts it.
	shown := wordQuest()
	if a := ages(shown.Word.Word); !slices.Contains(a, 10) {
		t.Fatalf("word at age 10 = %q tagged %v, want tagged 10", shown.Word.Word, a)
	}
	qp := hp + "/quests/" + shown.ID.String()
	s.expect(http.StatusOK, "POST", qp+"/accept", tok, map[string]any{"member_id": kid.ID}, nil)

	// A grown-up moves the kid up to 16 on another device.
	s.expect(http.StatusOK, "PUT", memberPath+"/word-age", tok, map[string]any{"word_age": 16}, nil)
	now := wordQuest()
	if now.Word.Word == shown.Word.Word {
		t.Fatalf("word did not change between age 10 and 16: %q", now.Word.Word)
	}

	// Done with the word the kid was shown: refused, nothing written.
	var e apiError
	if got := s.do("POST", qp+"/done", tok, map[string]any{"member_id": kid.ID, "word": shown.Word.Word}, &e); got != http.StatusConflict || e.Error.Code != "word_changed" {
		t.Fatalf("done with the stale word: %d %q, want 409 word_changed", got, e.Error.Code)
	}
	if got := completions(shown.ID); len(got) != 0 {
		t.Fatalf("refused done wrote completions %v", got)
	}
	var claimedBy *uuid.UUID
	if err := s.pool.QueryRow(ctx, "SELECT claimed_by FROM household_quests WHERE id = $1", shown.ID).Scan(&claimedBy); err != nil {
		t.Fatalf("read quest: %v", err)
	}
	if claimedBy == nil || *claimedBy != kid.ID {
		t.Fatalf("refused done released the quest: claimed_by = %v", claimedBy)
	}

	// Done with an explicit null word (shown no word) while the completion
	// copies a word: refused, nothing written.
	e = apiError{}
	if got := s.do("POST", qp+"/done", tok, map[string]any{"member_id": kid.ID, "word": nil}, &e); got != http.StatusConflict || e.Error.Code != "word_changed" {
		t.Fatalf("done with a null word: %d %q, want 409 word_changed", got, e.Error.Code)
	}
	if got := completions(shown.ID); len(got) != 0 {
		t.Fatalf("refused null-word done wrote completions %v", got)
	}

	// Done with the word the quest shows now: completes and copies it.
	s.expect(http.StatusOK, "POST", qp+"/done", tok, map[string]any{"member_id": kid.ID, "word": now.Word.Word}, nil)
	got := completions(shown.ID)
	if len(got) != 1 || got[0] != now.Word.Word {
		t.Fatalf("completions after done = %v, want exactly [%q]", got, now.Word.Word)
	}
	if a := ages(got[0]); !slices.Contains(a, 16) {
		t.Errorf("copied word %q tagged %v, want tagged 16", got[0], a)
	}

	// An ordinary quest is not checked: any word sent with done is ignored.
	var chore struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", hp+"/quests", tok, map[string]any{"name": "Chore", "points": 1}, &chore)
	cp := hp + "/quests/" + chore.ID.String()
	s.expect(http.StatusOK, "POST", cp+"/accept", tok, map[string]any{"member_id": kid.ID}, nil)
	s.expect(http.StatusOK, "POST", cp+"/done", tok, map[string]any{"member_id": kid.ID, "word": "not-a-word"}, nil)
	if got := completions(chore.ID); len(got) != 1 || got[0] != "" {
		t.Errorf("ordinary quest completions = %v, want one with no word", got)
	}
}
