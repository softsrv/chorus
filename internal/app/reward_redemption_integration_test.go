//go:build integration

package app_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// redeemWorld is one household with an admin, its family and reward
// services, and a direct pool for reading what landed.
type redeemWorld struct {
	t       *testing.T
	ctx     context.Context
	pool    *pgxpool.Pool
	family  *app.FamilyService
	rewards *app.RewardService
	admin   uuid.UUID
	h       app.Household
}

func newRedeemWorld(t *testing.T, prefix string) *redeemWorld {
	t.Helper()
	pool := testDB(t)
	mailer := &captureMailer{}
	authSvc := testAuthService(t, pool, mailer)
	q := db.New(pool)
	ctx := context.Background()
	admin := registerVerified(t, pool, authSvc, mailer, prefix).User.ID
	h, err := app.NewHouseholdService(q, pool).Create(ctx, admin, app.HouseholdInput{Name: "Redeem Home"})
	if err != nil {
		t.Fatalf("Create household: %v", err)
	}
	// Deleting the household cascades to its members, their points awards
	// and their reward requests. A 'reward' points award left behind would
	// make 000020's down refuse, so a rerun's migrate roundtrip would fail.
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM households WHERE id = $1", h.ID); err != nil {
			t.Errorf("delete household %s: %v", h.ID, err)
		}
	})
	return &redeemWorld{t: t, ctx: ctx, pool: pool, family: app.NewFamilyService(q, pool, 4),
		rewards: app.NewRewardService(q, pool), admin: admin, h: h}
}

// member creates a member with PIN 1234 holding points.
func (w *redeemWorld) member(name string, points int64) app.Member {
	w.t.Helper()
	m, err := w.family.Create(w.ctx, w.admin, w.h.ID, app.FamilyMemberInput{Name: name, PIN: "1234"}, "")
	if err != nil {
		w.t.Fatalf("Create member %s: %v", name, err)
	}
	if points > 0 {
		if m, err = w.family.AdjustPoints(w.ctx, w.admin, w.h.ID, m.ID, app.AdjustPointsInput{Points: num(points)}, ""); err != nil {
			w.t.Fatalf("AdjustPoints %s: %v", name, err)
		}
	}
	return m
}

func (w *redeemWorld) reward(desc string, cost int64) db.HouseholdReward {
	w.t.Helper()
	r, err := w.rewards.Create(w.ctx, w.admin, w.h.ID, app.RewardInput{Description: desc, Cost: num(cost)}, "")
	if err != nil {
		w.t.Fatalf("Create reward %s: %v", desc, err)
	}
	return r
}

func (w *redeemWorld) request(m app.Member, r db.HouseholdReward) db.RewardRedemption {
	w.t.Helper()
	red, created, err := w.rewards.RequestRedemption(w.ctx, w.admin, w.h.ID, r.ID, app.MemberAction{MemberID: m.ID, PIN: "1234"})
	if err != nil || !created {
		w.t.Fatalf("RequestRedemption(%s, %s): created %v, %v", m.Name, r.Description, created, err)
	}
	return red
}

// state reads the member's total, their 'reward' points awards (count and
// sum, and the reasons) and their reward_redemptions rows straight from the
// database.
func (w *redeemWorld) state(m app.Member) (total int32, rewardRows int, rewardSum int64, reasons string, requests int) {
	w.t.Helper()
	if err := w.pool.QueryRow(w.ctx, `SELECT points FROM family_members WHERE household_id = $1 AND id = $2`, w.h.ID, m.ID).Scan(&total); err != nil {
		w.t.Fatalf("read total: %v", err)
	}
	if err := w.pool.QueryRow(w.ctx, `SELECT count(*), COALESCE(sum(points), 0), COALESCE(string_agg(reason, '|'), '')
		FROM points_awards WHERE household_id = $1 AND member_id = $2 AND kind = 'reward'`, w.h.ID, m.ID).Scan(&rewardRows, &rewardSum, &reasons); err != nil {
		w.t.Fatalf("read awards: %v", err)
	}
	if err := w.pool.QueryRow(w.ctx, `SELECT count(*) FROM reward_redemptions WHERE household_id = $1 AND member_id = $2`, w.h.ID, m.ID).Scan(&requests); err != nil {
		w.t.Fatalf("read requests: %v", err)
	}
	return
}

func (w *redeemWorld) status(id uuid.UUID) string {
	w.t.Helper()
	var s string
	if err := w.pool.QueryRow(w.ctx, `SELECT status FROM reward_redemptions WHERE household_id = $1 AND id = $2`, w.h.ID, id).Scan(&s); err != nil {
		w.t.Fatalf("read status: %v", err)
	}
	return s
}

// TestIntegration_RewardRedemption covers the redemption flow at the service
// against Postgres: request (points untouched, snapshot, one pending per
// reward), the short request, the member and admin pending lists, approve
// (one debit of the snapshot, a 'Redeemed: <description>' history row, also
// under concurrent approvals), the short approval, reject, decided requests,
// member removal (alone and racing an approval) and the snapshot surviving an
// edited and deleted reward.
func TestIntegration_RewardRedemption(t *testing.T) {
	w := newRedeemWorld(t, "redeem")

	t.Run("request leaves points alone and a repeat writes no second row", func(t *testing.T) {
		sam := w.member("Sam", 120)
		movie := w.reward("Movie night", 100)
		red := w.request(sam, movie)
		if red.Status != "pending" || red.Description != "Movie night" || red.Cost != 100 || red.RewardID == nil || *red.RewardID != movie.ID || red.DecidedAt.Valid || red.StatusBy != nil {
			t.Errorf("request = %+v, want pending Movie night at 100 with nil status_by", red)
		}
		again, created, err := w.rewards.RequestRedemption(w.ctx, w.admin, w.h.ID, movie.ID, app.MemberAction{MemberID: sam.ID, PIN: "1234"})
		if err != nil || created || again.ID != red.ID {
			t.Errorf("repeat request: id %v created %v err %v, want the existing %v", again.ID, created, err, red.ID)
		}
		if total, rows, _, _, requests := w.state(sam); total != 120 || rows != 0 || requests != 1 {
			t.Errorf("after request: total %d, reward awards %d, requests %d; want 120, 0, 1", total, rows, requests)
		}

		mine, err := w.rewards.ListMemberPending(w.ctx, w.admin, w.h.ID, sam.ID, "1234", "")
		if err != nil || len(mine) != 1 || mine[0].ID != red.ID {
			t.Errorf("ListMemberPending with member PIN = %v, %v; want the request", mine, err)
		}
		if _, err := w.rewards.ListMemberPending(w.ctx, w.admin, w.h.ID, uuid.New(), "1234", ""); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("ListMemberPending unknown member: %v, want ErrNotFound", err)
		}
		pending, err := w.rewards.ListPending(w.ctx, w.admin, w.h.ID, "")
		if err != nil {
			t.Fatalf("ListPending: %v", err)
		}
		found := false
		for _, p := range pending {
			if p.ID == red.ID {
				found = p.MemberName == "Sam" && p.Description == "Movie night" && p.Cost == 100
			}
		}
		if !found {
			t.Errorf("ListPending = %+v, want the request with Sam, Movie night, 100", pending)
		}
	})

	t.Run("a short member's request is refused and nothing is written", func(t *testing.T) {
		ana := w.member("Ana", 120)
		pizza := w.reward("Pizza night", 150)
		_, _, err := w.rewards.RequestRedemption(w.ctx, w.admin, w.h.ID, pizza.ID, app.MemberAction{MemberID: ana.ID, PIN: "1234"})
		var vErr *app.ValidationError
		if !errors.As(err, &vErr) || vErr.Fields["points"] == "" {
			t.Fatalf("short request: %v, want ValidationError on points", err)
		}
		if _, _, _, _, requests := w.state(ana); requests != 0 {
			t.Errorf("short request wrote %d rows", requests)
		}
		if _, _, err := w.rewards.RequestRedemption(w.ctx, w.admin, w.h.ID, pizza.ID, app.MemberAction{MemberID: ana.ID, PIN: "9999"}); !errors.Is(err, app.ErrWrongPIN) {
			t.Errorf("wrong member PIN: %v, want ErrWrongPIN", err)
		}
		if _, _, err := w.rewards.RequestRedemption(w.ctx, w.admin, w.h.ID, uuid.New(), app.MemberAction{MemberID: ana.ID, PIN: "1234"}); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("unknown reward: %v, want ErrNotFound", err)
		}
	})

	t.Run("approve debits the snapshot once; decided requests are not found", func(t *testing.T) {
		ben := w.member("Ben", 120)
		movie := w.reward("Movie night", 100)
		red := w.request(ben, movie)
		approved, member, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, red.ID, "")
		if err != nil {
			t.Fatalf("Approve: %v", err)
		}
		if approved.Status != "approved" || !approved.DecidedAt.Valid || member.Points != 20 || approved.StatusBy == nil || *approved.StatusBy != w.admin {
			t.Errorf("Approve = %+v, member points %d; want approved with decided_at and status_by=%v, 20", approved, member.Points, w.admin)
		}
		if total, rows, sum, reasons, _ := w.state(ben); total != 20 || rows != 1 || sum != -100 || reasons != "Redeemed: Movie night" {
			t.Errorf("after approve: total %d, reward awards %d sum %d %q; want 20, 1, -100, Redeemed: Movie night", total, rows, sum, reasons)
		}
		if _, _, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, red.ID, ""); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("second approve: %v, want ErrNotFound", err)
		}
		if _, err := w.rewards.Reject(w.ctx, w.admin, w.h.ID, red.ID, ""); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("reject after approve: %v, want ErrNotFound", err)
		}
		if total, rows, _, _, _ := w.state(ben); total != 20 || rows != 1 {
			t.Errorf("after refused repeats: total %d, reward awards %d; want 20, 1", total, rows)
		}
	})

	t.Run("concurrent approvals debit once", func(t *testing.T) {
		cara := w.member("Cara", 120)
		movie := w.reward("Movie night", 100)
		red := w.request(cara, movie)
		const n = 4
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, errs[i] = w.rewards.Approve(w.ctx, w.admin, w.h.ID, red.ID, "")
			}()
		}
		wg.Wait()
		ok := 0
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case !errors.Is(err, app.ErrNotFound):
				t.Errorf("concurrent approve: unexpected %v", err)
			}
		}
		if ok != 1 {
			t.Errorf("%d approvals succeeded, want 1", ok)
		}
		if total, rows, sum, _, _ := w.state(cara); total != 20 || rows != 1 || sum != -100 {
			t.Errorf("after concurrent approvals: total %d, reward awards %d sum %d; want 20, 1, -100", total, rows, sum)
		}
	})

	t.Run("a repeat request racing a reject never answers not found", func(t *testing.T) {
		fay := w.member("Fay", 500)
		movie := w.reward("Movie night", 100)
		for round := range 20 {
			red, _, err := w.rewards.RequestRedemption(w.ctx, w.admin, w.h.ID, movie.ID, app.MemberAction{MemberID: fay.ID, PIN: "1234"})
			if err != nil {
				t.Fatalf("round %d: first request: %v", round, err)
			}
			var reqErr, rejErr error
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _, reqErr = w.rewards.RequestRedemption(w.ctx, w.admin, w.h.ID, movie.ID, app.MemberAction{MemberID: fay.ID, PIN: "1234"})
			}()
			go func() { defer wg.Done(); _, rejErr = w.rewards.Reject(w.ctx, w.admin, w.h.ID, red.ID, "") }()
			wg.Wait()
			if reqErr != nil {
				t.Errorf("round %d: repeat request racing a reject: %v, want the existing or a fresh request", round, reqErr)
			}
			if rejErr != nil {
				t.Errorf("round %d: reject: %v", round, rejErr)
			}
			var pending int
			if err := w.pool.QueryRow(w.ctx, `SELECT count(*) FROM reward_redemptions
				WHERE household_id = $1 AND member_id = $2 AND reward_id = $3 AND status = 'pending'`, w.h.ID, fay.ID, movie.ID).Scan(&pending); err != nil {
				t.Fatalf("count pending: %v", err)
			}
			if pending > 1 {
				t.Errorf("round %d: %d pending requests for one reward, want at most 1", round, pending)
			}
			// Clear any fresh request so the next round starts from one.
			if _, err := w.pool.Exec(w.ctx, `UPDATE reward_redemptions SET status = 'rejected', decided_at = NOW()
				WHERE household_id = $1 AND member_id = $2 AND status = 'pending'`, w.h.ID, fay.ID); err != nil {
				t.Fatalf("clear pending: %v", err)
			}
		}
		if total, rows, _, _, _ := w.state(fay); total != 500 || rows != 0 {
			t.Errorf("after the races: total %d, reward awards %d; want 500, 0", total, rows)
		}
	})

	t.Run("approval refused when the member is now short; reject still works", func(t *testing.T) {
		dee := w.member("Dee", 120)
		movie := w.reward("Movie night", 100)
		red := w.request(dee, movie)
		if _, err := w.family.AdjustPoints(w.ctx, w.admin, w.h.ID, dee.ID, app.AdjustPointsInput{Points: num(-50)}, ""); err != nil {
			t.Fatalf("AdjustPoints: %v", err)
		}
		_, _, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, red.ID, "")
		var ipErr *app.InsufficientPointsError
		if !errors.As(err, &ipErr) {
			t.Fatalf("short approve: %v, want InsufficientPointsError", err)
		}
		if want := "Can't approve Movie night for Dee: Dee has 70 points and it costs 100. Nothing was taken."; err.Error() != want {
			t.Errorf("short approve message = %q, want %q", err.Error(), want)
		}
		if total, rows, _, _, _ := w.state(dee); total != 70 || rows != 0 {
			t.Errorf("after short approve: total %d, reward awards %d; want 70, 0", total, rows)
		}
		if s := w.status(red.ID); s != "pending" {
			t.Errorf("status after short approve = %q, want pending", s)
		}
		rejected, err := w.rewards.Reject(w.ctx, w.admin, w.h.ID, red.ID, "")
		if err != nil || rejected.Status != "rejected" || !rejected.DecidedAt.Valid || rejected.StatusBy == nil || *rejected.StatusBy != w.admin {
			t.Fatalf("Reject: %+v, %v; want rejected with decided_at and status_by=%v", rejected, err, w.admin)
		}
		if total, rows, _, _, _ := w.state(dee); total != 70 || rows != 0 {
			t.Errorf("after reject: total %d, reward awards %d; want 70, 0", total, rows)
		}
		if _, _, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, red.ID, ""); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("approve after reject: %v, want ErrNotFound", err)
		}
	})

	t.Run("removing the member cancels the request", func(t *testing.T) {
		eli := w.member("Eli", 120)
		movie := w.reward("Movie night", 100)
		red := w.request(eli, movie)
		// The member delete cascades to the request, so record each status
		// change inside Remove's transaction to see the cancel itself.
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS test_redemption_status_log (id UUID, status TEXT, status_by UUID)`,
			`CREATE OR REPLACE FUNCTION test_log_redemption_status() RETURNS trigger LANGUAGE plpgsql AS $$
			 BEGIN INSERT INTO test_redemption_status_log VALUES (NEW.id, NEW.status, NEW.status_by); RETURN NEW; END $$`,
			`CREATE OR REPLACE TRIGGER test_redemption_status_log AFTER UPDATE ON reward_redemptions
			 FOR EACH ROW EXECUTE FUNCTION test_log_redemption_status()`,
		} {
			if _, err := w.pool.Exec(w.ctx, stmt); err != nil {
				t.Fatalf("install status log: %v", err)
			}
		}
		t.Cleanup(func() {
			for _, stmt := range []string{
				`DROP TRIGGER IF EXISTS test_redemption_status_log ON reward_redemptions`,
				`DROP FUNCTION IF EXISTS test_log_redemption_status()`,
				`DROP TABLE IF EXISTS test_redemption_status_log`,
			} {
				if _, err := w.pool.Exec(context.Background(), stmt); err != nil {
					t.Errorf("drop status log: %v", err)
				}
			}
		})
		if err := w.family.Remove(w.ctx, w.admin, w.h.ID, eli.ID, ""); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		var logged string
		var loggedBy *uuid.UUID
		if err := w.pool.QueryRow(w.ctx, `SELECT COALESCE(string_agg(status, ','), ''), status_by FROM test_redemption_status_log WHERE id = $1 GROUP BY status_by`, red.ID).Scan(&logged, &loggedBy); err != nil {
			t.Fatalf("read status log: %v", err)
		}
		if logged != "cancelled" {
			t.Errorf("Remove moved the request through %q, want cancelled", logged)
		}
		if loggedBy == nil || *loggedBy != w.admin {
			t.Errorf("Remove set status_by = %v, want %v", loggedBy, w.admin)
		}
		if _, _, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, red.ID, ""); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("approve after removal: %v, want ErrNotFound", err)
		}
		if _, err := w.rewards.Reject(w.ctx, w.admin, w.h.ID, red.ID, ""); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("reject after removal: %v, want ErrNotFound", err)
		}
	})

	t.Run("removal racing an approval never deadlocks or debits a removed member", func(t *testing.T) {
		for i := range 5 {
			m := w.member("Fay", 120)
			red := w.request(m, w.reward("Movie night", 100))
			var approveErr, removeErr error
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); _, _, approveErr = w.rewards.Approve(w.ctx, w.admin, w.h.ID, red.ID, "") }()
			go func() { defer wg.Done(); removeErr = w.family.Remove(w.ctx, w.admin, w.h.ID, m.ID, "") }()
			wg.Wait()
			if removeErr != nil {
				t.Errorf("round %d: Remove: %v", i, removeErr)
			}
			if approveErr != nil && !errors.Is(approveErr, app.ErrNotFound) {
				t.Errorf("round %d: Approve: %v, want success or ErrNotFound", i, approveErr)
			}
		}
	})

	t.Run("approval charges the snapshot after the reward is edited and deleted", func(t *testing.T) {
		gus := w.member("Gus", 120)
		movie := w.reward("Movie night", 100)
		red := w.request(gus, movie)
		if _, err := w.rewards.Update(w.ctx, w.admin, w.h.ID, movie.ID, app.RewardInput{Description: "Cinema trip", Cost: num(500)}, ""); err != nil {
			t.Fatalf("Update reward: %v", err)
		}
		if err := w.rewards.Delete(w.ctx, w.admin, w.h.ID, movie.ID, ""); err != nil {
			t.Fatalf("Delete reward: %v", err)
		}
		approved, member, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, red.ID, "")
		if err != nil {
			t.Fatalf("Approve after delete: %v", err)
		}
		if approved.RewardID != nil || approved.Cost != 100 || member.Points != 20 {
			t.Errorf("Approve after delete: %+v points %d; want reward_id nil, cost 100, 20 points", approved, member.Points)
		}
		if _, _, sum, reasons, _ := w.state(gus); sum != -100 || reasons != "Redeemed: Movie night" {
			t.Errorf("history after snapshot approve: %d %q; want -100 Redeemed: Movie night", sum, reasons)
		}
	})
}

func TestIntegration_RewardHistoryPaging(t *testing.T) {
	w := newRedeemWorld(t, "rewardpaging")
	member := w.member("Hal", 101)
	reward := w.reward("Game time", 1)
	var newestFirst [101]uuid.UUID
	for i := range newestFirst {
		approved, _, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, w.request(member, reward).ID, "")
		if err != nil {
			t.Fatalf("Approve request %d: %v", i, err)
		}
		// Pin distinct approval times so the expected slice is independent of
		// the clock and of the IDs the service happens to generate.
		if _, err := w.pool.Exec(w.ctx, `UPDATE reward_redemptions SET decided_at = $1 WHERE household_id = $2 AND id = $3`,
			time.Date(2026, 11, 18, 10, i, 0, 0, time.UTC), w.h.ID, approved.ID); err != nil {
			t.Fatalf("pin decided_at: %v", err)
		}
		newestFirst[len(newestFirst)-1-i] = approved.ID
	}
	for _, tc := range directHistoryPages {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := w.rewards.RewardHistory(w.ctx, w.admin, w.h.ID, member.ID, "1234", "", tc.limit, tc.offset)
			if err != nil || len(rows) != tc.count {
				t.Fatalf("RewardHistory: got %d rows, err %v; want %d rows", len(rows), err, tc.count)
			}
			for i, row := range rows {
				if want := newestFirst[tc.start+i]; row.ID != want {
					t.Fatalf("row %d: ID %v, want %v", i, row.ID, want)
				}
			}
		})
	}
}

// TestIntegration_RewardHistory covers RewardHistory at the service against
// Postgres: requests approved through Approve come back with the snapshotted
// description and cost and their decided_at, newest approval first (ties by
// id DESC); limit and offset page through them and are clamped; a member
// with none gets an empty, non-nil slice.
func TestIntegration_RewardHistory(t *testing.T) {
	w := newRedeemWorld(t, "rewardhistory")
	hal := w.member("Hal", 500)
	movie := w.reward("Movie night", 100)
	pizza := w.reward("Pizza night", 150)
	game := w.reward("Game time", 20)

	approve := func(r db.HouseholdReward, decidedAt time.Time) db.RewardRedemption {
		t.Helper()
		approved, _, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, w.request(hal, r).ID, "")
		if err != nil {
			t.Fatalf("Approve %s: %v", r.Description, err)
		}
		// Pin the approval time so the order is decided by the data, not by
		// how fast the approvals ran.
		if _, err := w.pool.Exec(w.ctx, `UPDATE reward_redemptions SET decided_at = $1 WHERE id = $2`, decidedAt, approved.ID); err != nil {
			t.Fatalf("pin decided_at: %v", err)
		}
		return approved
	}
	movieRed := approve(movie, time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC))
	pizzaRed := approve(pizza, time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC))
	// The same approval time as pizza: id DESC puts the later request first.
	gameRed := approve(game, time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC))

	history, err := w.rewards.RewardHistory(w.ctx, w.admin, w.h.ID, hal.ID, "1234", "", 50, 0)
	if err != nil {
		t.Fatalf("RewardHistory: %v", err)
	}
	type item struct {
		id   uuid.UUID
		desc string
		cost int32
		at   string
	}
	got := make([]item, 0, len(history))
	for _, r := range history {
		if r.Status != "approved" || !r.DecidedAt.Valid || r.MemberID != hal.ID || r.HouseholdID != w.h.ID {
			t.Errorf("history row %+v: want an approved row of Hal with decided_at", r)
		}
		got = append(got, item{r.ID, r.Description, r.Cost, r.DecidedAt.Time.UTC().Format("2006-01-02T15:04:05Z")})
	}
	want := []item{
		{gameRed.ID, "Game time", 20, "2026-11-18T10:00:00Z"},
		{pizzaRed.ID, "Pizza night", 150, "2026-11-18T10:00:00Z"},
		{movieRed.ID, "Movie night", 100, "2026-11-16T10:00:00Z"},
	}
	if len(got) != len(want) {
		t.Fatalf("history = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("history[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}

	// The admin reads it too (no admin PIN set, so no header is needed).
	if adminView, err := w.rewards.RewardHistory(w.ctx, w.admin, w.h.ID, hal.ID, "", "", 50, 0); err != nil || len(adminView) != 3 {
		t.Errorf("admin RewardHistory = %d rows, %v; want 3", len(adminView), err)
	}

	page := func(limit, offset int32) []uuid.UUID {
		t.Helper()
		rows, err := w.rewards.RewardHistory(w.ctx, w.admin, w.h.ID, hal.ID, "1234", "", limit, offset)
		if err != nil {
			t.Fatalf("RewardHistory(limit %d, offset %d): %v", limit, offset, err)
		}
		ids := make([]uuid.UUID, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return ids
	}
	if ids := page(1, 1); len(ids) != 1 || ids[0] != pizzaRed.ID {
		t.Errorf("limit 1 offset 1 = %v, want [%v]", ids, pizzaRed.ID)
	}
	if ids := page(2, 2); len(ids) != 1 || ids[0] != movieRed.ID {
		t.Errorf("limit 2 offset 2 = %v, want [%v]", ids, movieRed.ID)
	}
	if ids := page(0, -5); len(ids) != 3 || ids[0] != gameRed.ID {
		t.Errorf("limit 0 offset -5 (clamped to 50, 0) = %v, want all three from %v", ids, gameRed.ID)
	}
	if ids := page(1000, 0); len(ids) != 3 {
		t.Errorf("limit 1000 (clamped to 100) = %v, want all three", ids)
	}
	if ids := page(50, 3); ids == nil || len(ids) != 0 {
		t.Errorf("offset past the end = %#v, want empty", ids)
	}

	// A member with nothing approved: an empty, non-nil slice.
	ivy := w.member("Ivy", 0)
	none, err := w.rewards.RewardHistory(w.ctx, w.admin, w.h.ID, ivy.ID, "1234", "", 50, 0)
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("RewardHistory for a member with none = %#v, %v; want an empty, non-nil slice", none, err)
	}

	historyIDs := func(t *testing.T, m app.Member) []uuid.UUID {
		t.Helper()
		rows, err := w.rewards.RewardHistory(w.ctx, w.admin, w.h.ID, m.ID, "1234", "", 50, 0)
		if err != nil {
			t.Fatalf("RewardHistory(%s): %v", m.Name, err)
		}
		ids := make([]uuid.UUID, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return ids
	}

	// Only approved requests are history: a pending, a rejected and a
	// cancelled request of the same member stay out, and the pending one
	// shows up once it is approved.
	t.Run("only approved requests are history", func(t *testing.T) {
		jo := w.member("Jo", 500)
		pending := w.request(jo, w.reward("Bike ride", 30))
		rejected := w.request(jo, w.reward("Ice cream", 40))
		if _, err := w.rewards.Reject(w.ctx, w.admin, w.h.ID, rejected.ID, ""); err != nil {
			t.Fatalf("Reject: %v", err)
		}
		// Remove cancels a member's requests but then deletes the member
		// (cascading the rows), so a cancelled row of a member who is still
		// here is written directly, as the cancel would leave it.
		cancelled := w.request(jo, w.reward("Zoo trip", 50))
		if _, err := w.pool.Exec(w.ctx, `UPDATE reward_redemptions SET status = 'cancelled', decided_at = NOW() WHERE id = $1`, cancelled.ID); err != nil {
			t.Fatalf("cancel request: %v", err)
		}
		approved, _, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, w.request(jo, w.reward("Board game", 60)).ID, "")
		if err != nil {
			t.Fatalf("Approve: %v", err)
		}
		for id, want := range map[uuid.UUID]string{pending.ID: "pending", rejected.ID: "rejected", cancelled.ID: "cancelled", approved.ID: "approved"} {
			if got := w.status(id); got != want {
				t.Fatalf("status of %v = %q, want %q", id, got, want)
			}
		}
		if ids := historyIDs(t, jo); len(ids) != 1 || ids[0] != approved.ID {
			t.Errorf("history = %v, want only the approved %v", ids, approved.ID)
		}

		if _, _, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, pending.ID, ""); err != nil {
			t.Fatalf("Approve the pending request: %v", err)
		}
		ids := historyIDs(t, jo)
		if len(ids) != 2 {
			t.Fatalf("history after approving the pending request = %v, want two", ids)
		}
		seen := map[uuid.UUID]bool{ids[0]: true, ids[1]: true}
		if !seen[pending.ID] || !seen[approved.ID] {
			t.Errorf("history = %v, want %v and %v", ids, pending.ID, approved.ID)
		}
	})

	// A history item keeps the description and cost snapshotted on the
	// request: editing the reward and then deleting it (reward_id becomes
	// NULL) changes nothing and the item is still returned.
	t.Run("history keeps the snapshot after the reward is edited and deleted", func(t *testing.T) {
		kim := w.member("Kim", 500)
		trip := w.reward("Beach trip", 120)
		approved, _, err := w.rewards.Approve(w.ctx, w.admin, w.h.ID, w.request(kim, trip).ID, "")
		if err != nil {
			t.Fatalf("Approve: %v", err)
		}
		read := func(stage string) db.RewardRedemption {
			t.Helper()
			rows, err := w.rewards.RewardHistory(w.ctx, w.admin, w.h.ID, kim.ID, "1234", "", 50, 0)
			if err != nil || len(rows) != 1 {
				t.Fatalf("history %s = %+v, %v; want one item", stage, rows, err)
			}
			return rows[0]
		}
		before := read("after approval")
		if before.ID != approved.ID || before.Description != "Beach trip" || before.Cost != 120 || before.RewardID == nil || *before.RewardID != trip.ID {
			t.Fatalf("history after approval = %+v, want Beach trip at 120 for reward %v", before, trip.ID)
		}

		if _, err := w.rewards.Update(w.ctx, w.admin, w.h.ID, trip.ID, app.RewardInput{Description: "Mountain trip", Cost: num(900)}, ""); err != nil {
			t.Fatalf("Update reward: %v", err)
		}
		// Same item, same snapshot, same approval time.
		sameItem := func(got db.RewardRedemption) bool {
			return got.ID == before.ID && got.Description == "Beach trip" && got.Cost == 120 && got.Status == "approved" &&
				got.DecidedAt.Valid && got.DecidedAt.Time.Equal(before.DecidedAt.Time)
		}
		if edited := read("after edit"); !sameItem(edited) || edited.RewardID == nil || *edited.RewardID != trip.ID {
			t.Errorf("history after edit = %+v, want unchanged %+v", edited, before)
		}

		if err := w.rewards.Delete(w.ctx, w.admin, w.h.ID, trip.ID, ""); err != nil {
			t.Fatalf("Delete reward: %v", err)
		}
		if deleted := read("after delete"); !sameItem(deleted) || deleted.RewardID != nil {
			t.Errorf("history after delete = %+v, want Beach trip at 120, decided %v, reward_id nil", deleted, before.DecidedAt.Time)
		}
	})
}
