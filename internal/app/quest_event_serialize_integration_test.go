//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// Claim 1.11: the endings of sibling completions of one event quest (reject,
// approve, a member's removal) serialize on the quest row lock, so each
// decides "is this the last pending one" and "was a sibling approved" from a
// snapshot that holds the others' commits. Helpers live in
// quest_event_integration_test.go and quest_event_rules_integration_test.go.

// twoPendingEvent is an event quest with two pending completions, Ann's
// (first) and Ben's, made by converting a recurring quest both marked done;
// Cat is a third member to try the quest with afterwards.
type twoPendingEvent struct {
	w                *scheduleWorld
	quest            uuid.UUID
	ann, ben, cat    uuid.UUID
	annComp, benComp uuid.UUID
}

func newTwoPendingEvent(t *testing.T) twoPendingEvent {
	t.Helper()
	w := newScheduleWorld(t, "evserial")
	e := twoPendingEvent{w: w, ann: w.member("Ann"), ben: w.member("Ben"), cat: w.member("Cat")}
	e.quest = w.quest(app.QuestInput{Name: "Recurring", Points: num(2), RepeatDays: num(1)})
	for _, m := range []uuid.UUID{e.ann, e.ben} {
		// Each pass is a fresh completion: the cooldown is cleared so the quest can be accepted again.
		if _, err := w.pool.Exec(w.ctx, `UPDATE household_quests SET available_at = NULL WHERE household_id = $1 AND id = $2`, w.h, e.quest); err != nil {
			t.Fatalf("clear cooldown: %v", err)
		}
		w.mustAccept(e.quest, m)
		w.markDone(e.quest, m)
	}
	ids, _ := w.completions(e.quest)
	e.annComp, e.benComp = ids[0], ids[1]
	if _, err := w.quests.Update(w.ctx, w.admin, w.h, e.quest, app.QuestInput{Name: "Recurring", Points: num(2), EventStartDate: dateField(w.date(0)), EventEndDate: dateField(w.date(2))}, w.pin); err != nil {
		t.Fatalf("convert: %v", err)
	}
	w.wantState("converted", e.quest, "open", true, true)
	return e
}

// ending is one way a completion (or its member) leaves pending.
type ending struct {
	name string
	run  func(ctx context.Context, e twoPendingEvent) error
}

func (e twoPendingEvent) reject(comp uuid.UUID) ending {
	return ending{"reject", func(ctx context.Context, e twoPendingEvent) error {
		_, err := e.w.quests.Reject(ctx, e.w.admin, e.w.h, comp, e.w.pin)
		return err
	}}
}

func (e twoPendingEvent) approve(comp uuid.UUID) ending {
	return ending{"approve", func(ctx context.Context, e twoPendingEvent) error {
		_, _, _, _, err := e.w.quests.Approve(ctx, e.w.admin, e.w.h, comp, e.w.pin)
		return err
	}}
}

// remove takes the member out of the household, cancelling their completion.
func (e twoPendingEvent) remove(member uuid.UUID) ending {
	return ending{"remove", func(ctx context.Context, e twoPendingEvent) error {
		return e.w.family.Remove(ctx, e.w.admin, e.w.h, member, e.w.pin)
	}}
}

// questAwards is how many quest point awards the household has.
func (w *scheduleWorld) questAwards() int {
	w.t.Helper()
	var n int
	if err := w.pool.QueryRow(w.ctx, `SELECT count(*) FROM points_awards WHERE household_id = $1 AND kind = 'quest'`, w.h).Scan(&n); err != nil {
		w.t.Fatalf("count quest awards: %v", err)
	}
	return n
}

// wantEnd checks the quest after both endings: no completion pending, the
// quest done (a sibling was approved) or reopened and claimable by Cat, and
// the stars paid awards times.
func (e twoPendingEvent) wantEnd(label string, done bool, awards int) {
	e.w.t.Helper()
	_, statuses := e.w.completions(e.quest)
	for _, st := range statuses {
		if st == "pending" {
			e.w.t.Fatalf("%s: a completion is still pending: %v", label, statuses)
		}
	}
	e.w.wantState(label, e.quest, "open", done, false)
	if got := e.w.questAwards(); got != awards {
		e.w.t.Fatalf("%s: %d quest awards, want %d", label, got, awards)
	}
	if done {
		e.w.wantTaken(label, e.quest, e.cat)
		return
	}
	if got := e.w.mustAccept(e.quest, e.cat); !isHeldBy(got.ClaimedBy, e.cat) {
		e.w.t.Fatalf("%s: the reopened event was not claimable: held by %v", label, got.ClaimedBy)
	}
}

// pairCase is two endings of the two pending completions and the end state
// every serial order of them gives.
type pairCase struct {
	name        string
	first, then func(e twoPendingEvent) ending
	done        bool
	awards      int
}

var pairCases = []pairCase{
	{"reject both", func(e twoPendingEvent) ending { return e.reject(e.annComp) }, func(e twoPendingEvent) ending { return e.reject(e.benComp) }, false, 0},
	{"reject one, remove the other's marker", func(e twoPendingEvent) ending { return e.reject(e.benComp) }, func(e twoPendingEvent) ending { return e.remove(e.ann) }, false, 0},
	{"approve one, reject the other", func(e twoPendingEvent) ending { return e.approve(e.annComp) }, func(e twoPendingEvent) ending { return e.reject(e.benComp) }, true, 1},
	{"reject one, approve the other", func(e twoPendingEvent) ending { return e.reject(e.annComp) }, func(e twoPendingEvent) ending { return e.approve(e.benComp) }, true, 1},
	{"approve one, remove the other's marker", func(e twoPendingEvent) ending { return e.approve(e.annComp) }, func(e twoPendingEvent) ending { return e.remove(e.ben) }, true, 1},
	{"remove one's marker, approve the other", func(e twoPendingEvent) ending { return e.remove(e.ann) }, func(e twoPendingEvent) ending { return e.approve(e.benComp) }, true, 1},
	{"approve both", func(e twoPendingEvent) ending { return e.approve(e.annComp) }, func(e twoPendingEvent) ending { return e.approve(e.benComp) }, true, 2},
}

// TestIntegration_EventSiblingEndingsSerial proves claim 1.11 one ending
// after the other, in both orders: the quest reopens only when the last
// pending completion ends without an approved sibling, and an approval of
// either leaves it done with the stars paid once.
func TestIntegration_EventSiblingEndingsSerial(t *testing.T) {
	for _, tc := range pairCases {
		for _, swap := range []bool{false, true} {
			name := tc.name
			if swap {
				name += " (swapped)"
			}
			t.Run(name, func(t *testing.T) {
				e := newTwoPendingEvent(t)
				a, b := tc.first(e), tc.then(e)
				if swap {
					a, b = b, a
				}
				if err := a.run(e.w.ctx, e); err != nil {
					t.Fatalf("first ending (%s): %v", a.name, err)
				}
				e.w.wantState("one ending left", e.quest, "open", true, true)
				if err := b.run(e.w.ctx, e); err != nil {
					t.Fatalf("second ending (%s): %v", b.name, err)
				}
				e.wantEnd(tc.name, tc.done, tc.awards)
			})
		}
	}
}

// TestIntegration_EventSiblingEndingsConcurrent proves claim 1.11 with two
// real transactions: both endings are held at the quest row lock (a blocker
// holds it) before either decides, then released together. Each ends with
// the state some serial order gives: never a quest closed with nothing
// pending, never one reopened after a sibling was approved, never the stars
// paid twice for one.
func TestIntegration_EventSiblingEndingsConcurrent(t *testing.T) {
	for _, tc := range pairCases {
		t.Run(tc.name, func(t *testing.T) {
			e := newTwoPendingEvent(t)
			w := e.w
			ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
			defer cancel()
			poller, err := pgx.ConnectConfig(ctx, w.pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatalf("connect lock poller: %v", err)
			}
			defer func() { _ = poller.Close(context.Background()) }()
			blocker, err := w.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin blocker: %v", err)
			}
			defer func() { _ = blocker.Rollback(context.Background()) }()
			var blockerPID int32
			if err := blocker.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID); err != nil {
				t.Fatalf("read blocker PID: %v", err)
			}
			if _, err := w.q.WithTx(blocker).LockHouseholdQuest(ctx, db.LockHouseholdQuestParams{HouseholdID: w.h, ID: e.quest}); err != nil {
				t.Fatalf("lock the quest in the blocker: %v", err)
			}

			results := make(chan error, 2)
			for _, end := range []ending{tc.first(e), tc.then(e)} {
				go func() { results <- end.run(ctx, e) }()
			}

			// Both must be waiting on the quest row the blocker holds: neither
			// has read its siblings yet. One waiter can queue behind the other
			// on the row's tuple lock, so follow the chain back to the blocker.
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				var waiting int
				if err := poller.QueryRow(ctx, `WITH RECURSIVE waiting(pid) AS (
					SELECT $1::int
					UNION
					SELECT a.pid FROM pg_stat_activity a JOIN waiting w
					  ON w.pid = ANY(pg_blocking_pids(a.pid))
					WHERE a.wait_event_type = 'Lock' AND a.query LIKE '%FROM household_quests%FOR UPDATE%'
				) SELECT count(*) - 1 FROM waiting`, blockerPID).Scan(&waiting); err != nil {
					t.Fatalf("observe both endings waiting for the quest lock: %v", err)
				}
				if waiting == 2 {
					break
				}
				select {
				case err := <-results:
					t.Fatalf("an ending returned before the quest lock was released: %v", err)
				case <-ctx.Done():
					t.Fatalf("only %d endings waiting on the quest lock: %v", waiting, ctx.Err())
				case <-ticker.C:
				}
			}
			if err := blocker.Commit(ctx); err != nil {
				t.Fatalf("release the quest lock: %v", err)
			}
			for range 2 {
				select {
				case err := <-results:
					if err != nil {
						t.Fatalf("an ending failed: %v", err)
					}
				case <-ctx.Done():
					t.Fatalf("endings did not finish: %v", ctx.Err())
				}
			}
			e.wantEnd(tc.name, tc.done, tc.awards)
		})
	}
}
