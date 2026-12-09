//go:build integration

package app_test

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

func requirePointsRangeError(t *testing.T, err error) {
	t.Helper()
	var validation *app.ValidationError
	if !errors.As(err, &validation) || len(validation.Fields) != 1 || validation.Fields["points"] != "would make the total too large" {
		t.Fatalf("approval/adjustment error = %v, want points validation error: would make the total too large", err)
	}
}

func seedMemberPoints(t *testing.T, ctx context.Context, pool *pgxpool.Pool, householdID, memberID uuid.UUID, points int32) {
	t.Helper()
	tag, err := pool.Exec(ctx, `UPDATE family_members SET points = $3 WHERE household_id = $1 AND id = $2`, householdID, memberID, points)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed member points: %s, %v", tag, err)
	}
}

// checkCompletionAwardState checks the completion and its recorded member together.
// An unawarded completion must still have its original member record with a NULL award.
func checkCompletionAwardState(t *testing.T, ctx context.Context, pool *pgxpool.Pool, householdID, completionID, memberID uuid.UUID, wantAward *int32) {
	t.Helper()
	var status string
	var approvedAt *time.Time
	var award *int32
	err := pool.QueryRow(ctx, `SELECT c.status, c.approved_at, m.points_awarded
		FROM quest_completions c JOIN quest_completion_members m
		  ON m.household_id = c.household_id AND m.completion_id = c.id
		WHERE c.household_id = $1 AND c.id = $2 AND m.member_id = $3`, householdID, completionID, memberID).Scan(&status, &approvedAt, &award)
	if err != nil {
		t.Fatalf("read completion %s and member %s: %v", completionID, memberID, err)
	}
	if wantAward == nil {
		if status != "pending" || approvedAt != nil || award != nil {
			t.Errorf("completion %s/member %s: status %q, approved_at %v, award %v; want pending and unawarded", completionID, memberID, status, approvedAt, award)
		}
	} else if status != "approved" || approvedAt == nil || award == nil || *award != *wantAward {
		t.Errorf("completion %s/member %s: status %q, approved_at %v, award %v; want approved with %d points", completionID, memberID, status, approvedAt, award, *wantAward)
	}
}

func TestIntegration_QuestApprovalPointsLimit(t *testing.T) {
	w := newComboWorld(t, newComboHistoryBase(t, "questpointslimit"), "Quest Points Limit")
	ann := w.member("Ann")
	chore := w.chore("One point chore", 1)
	w.markDone(chore, ann, utc(10, 14, 0))
	id := w.last[chore]

	seedMemberPoints(t, w.ctx, w.pool, w.h.ID, ann, math.MaxInt32)
	_, _, _, _, err := w.quests.Approve(w.ctx, w.admin, w.h.ID, id, "")
	requirePointsRangeError(t, err)
	checkCompletionAwardState(t, w.ctx, w.pool, w.h.ID, id, ann, nil)
	if p, history := w.points(ann), w.history(ann); p != math.MaxInt32 || len(history) != 0 {
		t.Fatalf("refused approval left points %d and history %+v, want unchanged balance and no history", p, history)
	}

	seedMemberPoints(t, w.ctx, w.pool, w.h.ID, ann, math.MaxInt32-1)
	approved, member, _, members, err := w.quests.Approve(w.ctx, w.admin, w.h.ID, id, "")
	if err != nil {
		t.Fatalf("approve reaching the limit: %v", err)
	}
	if approved.ID != id || approved.Status != "approved" || approved.ApprovedAt == nil || member.ID != ann ||
		member.Points != math.MaxInt32 || len(members) != 1 || members[0].Member.Points != math.MaxInt32 || w.points(ann) != math.MaxInt32 {
		t.Fatalf("approval reaching the limit: %+v, member %+v, members %+v, stored points %d", approved, member, members, w.points(ann))
	}
	history := w.history(ann)
	if len(history) != 1 || history[0].HouseholdID != w.h.ID || history[0].MemberID != ann || history[0].Kind != "quest" ||
		history[0].Reason != "One point chore" || history[0].Points != 1 || !history[0].EarnedAt.Valid || !history[0].EarnedAt.Time.Equal(*approved.ApprovedAt) {
		t.Errorf("approval history = %+v, want one quest credit of 1 at approval time", history)
	}
	one := int32(1)
	checkCompletionAwardState(t, w.ctx, w.pool, w.h.ID, id, ann, &one)
}

func TestIntegration_QuestApprovalConcurrentPointsLimit(t *testing.T) {
	w := newComboWorld(t, newComboHistoryBase(t, "questpointsrace"), "Concurrent Quest Points")
	ann := w.member("Ann")
	a, b := w.chore("First chore", 1), w.chore("Second chore", 1)
	w.markDone(a, ann, utc(10, 14, 0))
	w.markDone(b, ann, utc(10, 15, 0))
	seedMemberPoints(t, w.ctx, w.pool, w.h.ID, ann, math.MaxInt32-1)

	ctx, cancel := context.WithTimeout(w.ctx, 15*time.Second)
	defer cancel()
	// The poller has its own session, leaving the fixture pool free for the
	// blocker and the two approval transactions.
	poller, err := pgx.ConnectConfig(ctx, w.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect lock poller: %v", err)
	}
	defer func() { _ = poller.Close(ctx) }()
	blocker, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin blocker: %v", err)
	}
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = blocker.Rollback(cleanupCtx)
	}()
	var blockerPID int32
	if err := blocker.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID); err != nil {
		t.Fatalf("read blocker PID: %v", err)
	}
	if _, err := w.q.WithTx(blocker).LockFamilyMember(ctx, db.LockFamilyMemberParams{HouseholdID: w.h.ID, ID: ann}); err != nil {
		t.Fatalf("lock member in blocker: %v", err)
	}

	type result struct {
		id   uuid.UUID
		name string
		err  error
	}
	results := make(chan result, 2)
	for _, attempt := range []result{{id: w.last[a], name: "First chore"}, {id: w.last[b], name: "Second chore"}} {
		go func() {
			_, _, _, _, attempt.err = w.quests.Approve(ctx, w.admin, w.h.ID, attempt.id, "")
			results <- attempt
		}()
	}

	// PostgreSQL can queue one waiter behind the other on the tuple lock.
	// Follow that chain back to this fixture's blocker, not unrelated locks.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		err := poller.QueryRow(ctx, `WITH RECURSIVE waiting(pid) AS (
			SELECT $1::int
			UNION
			SELECT a.pid FROM pg_stat_activity a JOIN waiting w
			  ON w.pid = ANY(pg_blocking_pids(a.pid))
			WHERE a.wait_event_type = 'Lock' AND a.query LIKE '%SELECT id FROM family_members%FOR UPDATE%'
		) SELECT count(*) - 1 FROM waiting`, blockerPID).Scan(&waiting)
		if err != nil {
			t.Fatalf("observe both approvals waiting for the fixture member lock: %v", err)
		}
		if waiting == 2 {
			break
		}
		select {
		case early := <-results:
			t.Fatalf("approval %s returned before the fixture lock was released: %v", early.id, early.err)
		case <-ctx.Done():
			t.Fatalf("only %d approvals waiting on the fixture member lock: %v", waiting, ctx.Err())
		case <-ticker.C:
		}
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatalf("release member lock: %v", err)
	}

	var winner string
	one := int32(1)
	for range 2 {
		select {
		case r := <-results:
			if r.err == nil {
				if winner != "" {
					t.Fatal("both approvals succeeded")
				}
				winner = r.name
				checkCompletionAwardState(t, ctx, w.pool, w.h.ID, r.id, ann, &one)
			} else {
				requirePointsRangeError(t, r.err)
				checkCompletionAwardState(t, ctx, w.pool, w.h.ID, r.id, ann, nil)
			}
		case <-ctx.Done():
			t.Fatalf("waiting for contending approvals: %v", ctx.Err())
		}
	}
	history := w.history(ann)
	if winner == "" || len(history) != 1 || history[0].Kind != "quest" || history[0].Reason != winner || history[0].Points != 1 || w.points(ann) != math.MaxInt32 {
		t.Errorf("winner %q, history %+v, points %d; want exactly the winning credit at the cap", winner, history, w.points(ann))
	}
}
