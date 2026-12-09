//go:build integration

package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// TestIntegration_QuestApproval walks a quest through its new lifecycle:
// a member accepts, abandons, another takes it, marks it done (releasing the
// holder and starting cooldown), the admin rejects it (cancelling cooldown)
// and approves it. Points move only on approval.
func TestIntegration_QuestApproval(t *testing.T) {
	pool := testDB(t)
	mailer := &captureMailer{}
	authSvc := testAuthService(t, pool, mailer)
	q := db.New(pool)
	households := app.NewHouseholdService(q, pool)
	quests := app.NewQuestService(q, pool)
	familySvc := app.NewFamilyService(q, pool, 4)
	combos := app.NewComboService(q, pool)
	ctx := context.Background()

	alice := registerVerified(t, pool, authSvc, mailer, "questapprove").User.ID
	h, err := households.Create(ctx, alice, app.HouseholdInput{Name: "Approval Family", Timezone: "America/Chicago"})
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	ann, err := familySvc.Create(ctx, alice, h.ID, app.FamilyMemberInput{Name: "Ann", PIN: "1111"}, "")
	if err != nil {
		t.Fatalf("create Ann: %v", err)
	}
	ben, err := familySvc.Create(ctx, alice, h.ID, app.FamilyMemberInput{Name: "Ben"}, "")
	if err != nil {
		t.Fatalf("create Ben: %v", err)
	}
	asAnn := app.MemberAction{MemberID: ann.ID, PIN: "1111"}
	asBen := app.MemberAction{MemberID: ben.ID}
	quest, err := quests.Create(ctx, alice, h.ID, app.QuestInput{Name: "Mow the lawn", Points: num(7), RepeatDays: num(3)}, "")
	if err != nil {
		t.Fatalf("create quest: %v", err)
	}
	points := func(memberID uuid.UUID) int32 {
		t.Helper()
		m, err := q.GetFamilyMember(ctx, db.GetFamilyMemberParams{HouseholdID: h.ID, ID: memberID})
		if err != nil {
			t.Fatalf("get member: %v", err)
		}
		return m.Points
	}
	get := func() app.QuestView {
		t.Helper()
		got, err := quests.Get(ctx, alice, h.ID, quest.ID)
		if err != nil {
			t.Fatalf("get quest: %v", err)
		}
		return got
	}
	pending := func(adminPin string) []app.PendingCompletion {
		t.Helper()
		rows, err := quests.ListPending(ctx, alice, h.ID, adminPin)
		if err != nil || rows == nil {
			t.Fatalf("list pending: %v %v", rows, err)
		}
		return rows
	}
	awards := func(memberID uuid.UUID) []db.PointsAward {
		t.Helper()
		rows, err := q.ListMemberPointsAwards(ctx, db.ListMemberPointsAwardsParams{HouseholdID: h.ID, MemberID: memberID, Limit: 100, Offset: 0})
		if err != nil {
			t.Fatalf("list points awards: %v", err)
		}
		return rows
	}

	// Declining is client-side: reading the quest writes nothing.
	if got := get(); got.ClaimedBy != nil || !app.QuestAvailable(got.HouseholdQuest, time.Now()) || got.AwaitingApproval {
		t.Fatalf("a read changed the quest: %+v", got)
	}
	if len(pending("")) != 0 {
		t.Error("a new household has quests waiting")
	}
	// Nobody holds it, so nobody can mark it done.
	if _, err := quests.MarkDone(ctx, alice, h.ID, quest.ID, asAnn); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("mark done unclaimed: %v, want ErrNotFound", err)
	}

	// Ann accepts. Ben can neither abandon nor finish Ann's quest.
	if _, err := quests.Accept(ctx, alice, h.ID, quest.ID, asAnn); err != nil {
		t.Fatalf("Ann accepts: %v", err)
	}
	if _, err := quests.Abandon(ctx, alice, h.ID, quest.ID, asBen); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("Ben abandons Ann's quest: %v, want ErrNotFound", err)
	}
	if _, err := quests.MarkDone(ctx, alice, h.ID, quest.ID, asBen); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("Ben marks Ann's quest done: %v, want ErrNotFound", err)
	}
	if _, err := quests.Abandon(ctx, alice, h.ID, quest.ID, app.MemberAction{MemberID: ann.ID, PIN: "9999"}); !errors.Is(err, app.ErrWrongPIN) {
		t.Errorf("Ann abandons with a wrong PIN: %v, want ErrWrongPIN", err)
	}
	if got := get(); got.ClaimedBy == nil || *got.ClaimedBy != ann.ID {
		t.Errorf("after refused actions: claimed_by %v, want Ann %v", got.ClaimedBy, ann.ID)
	}

	// Ann abandons: the quest is back in the pool and Ben can take it.
	abandoned, err := quests.Abandon(ctx, alice, h.ID, quest.ID, asAnn)
	if err != nil || abandoned.ClaimedBy != nil || abandoned.ClaimedAt.Valid || !app.QuestAvailable(abandoned.HouseholdQuest, time.Now()) {
		t.Fatalf("Ann abandons: %+v %v", abandoned, err)
	}
	if _, err := quests.Accept(ctx, alice, h.ID, quest.ID, asBen); err != nil {
		t.Fatalf("Ben accepts after abandon: %v", err)
	}

	// Ben marks it done: it releases holder, starts cooldown, and records a pending completion.
	// No points move yet.
	doneView, err := quests.MarkDone(ctx, alice, h.ID, quest.ID, asBen)
	if err != nil || doneView.ClaimedBy != nil || doneView.ClaimedAt.Valid || !doneView.CompletedAt.Valid ||
		!doneView.AvailableAt.Valid || !doneView.AwaitingApproval {
		t.Fatalf("Ben marks done: %+v %v", doneView, err)
	}
	if p := points(ben.ID); p != 0 {
		t.Errorf("points after mark done: %d, want 0", p)
	}
	// Ben no longer holds it, so marking done again is ErrNotFound.
	if _, err := quests.MarkDone(ctx, alice, h.ID, quest.ID, asBen); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("mark done twice: %v, want ErrNotFound", err)
	}
	rows := pending("")
	if len(rows) != 1 || rows[0].QuestID != quest.ID || rows[0].MemberName != "Ben" ||
		rows[0].Points != 7 || rows[0].MemberID != ben.ID {
		t.Errorf("pending: %+v", rows)
	}
	compID := rows[0].ID
	// Marking done changes no status by an admin: status_by stays NULL.
	if st, by := completionStatusBy(t, pool, compID); st != "pending" || by != nil {
		t.Errorf("after mark done: status %q status_by %v, want pending NULL", st, by)
	}
	// Once marked done, the member no longer holds it, so abandon is ErrNotFound.
	if _, err := quests.Abandon(ctx, alice, h.ID, quest.ID, asBen); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("abandon after mark done: %v, want ErrNotFound", err)
	}

	// Sent back (Reject): rejects only this pending completion, no points.
	// Since this completion started the running cooldown, cooldown is cancelled (available_at <= NOW()).
	rejected, err := quests.Reject(ctx, alice, h.ID, compID, "")
	if err != nil || rejected.ID != compID || rejected.Status != "rejected" || rejected.QuestID != quest.ID {
		t.Fatalf("reject: %+v %v", rejected, err)
	}
	if st, by := completionStatusBy(t, pool, compID); st != "rejected" || by == nil || *by != alice {
		t.Errorf("after reject: status %q status_by %v, want rejected by %v", st, by, alice)
	}
	if p := points(ben.ID); p != 0 {
		t.Errorf("points after reject: %d, want 0", p)
	}
	if got := awards(ben.ID); len(got) != 0 {
		t.Errorf("points awards after reject: %+v, want none", got)
	}
	if len(pending("")) != 0 {
		t.Error("a rejected completion is still waiting")
	}
	if got := get(); !app.QuestAvailable(got.HouseholdQuest, time.Now()) || got.ClaimedBy != nil {
		t.Errorf("after reject, quest should be available immediately: %+v", got)
	}
	// Re-rejecting or approving a non-pending completion is ErrNotFound.
	if _, err := quests.Reject(ctx, alice, h.ID, compID, ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("reject completion not pending: %v, want ErrNotFound", err)
	}
	if _, _, _, _, err := quests.Approve(ctx, alice, h.ID, compID, ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("approve completion not pending: %v, want ErrNotFound", err)
	}

	// Ben accepts again and marks done again.
	if _, err := quests.Accept(ctx, alice, h.ID, quest.ID, asBen); err != nil {
		t.Fatalf("accept after reject: %v", err)
	}
	if _, err := quests.MarkDone(ctx, alice, h.ID, quest.ID, asBen); err != nil {
		t.Fatalf("mark done again after reject: %v", err)
	}
	rows = pending("")
	if len(rows) != 1 {
		t.Fatalf("pending after second mark done: %d rows", len(rows))
	}
	comp2ID := rows[0].ID

	// Back-date done_at a day before approval to prove history entry earned_at uses approved_at, not done_at (CLM-3).
	backDatedDoneAt := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	if _, err := pool.Exec(ctx, `UPDATE quest_completions SET done_at = $2 WHERE id = $1`, comp2ID, backDatedDoneAt); err != nil {
		t.Fatalf("back-date completion: %v", err)
	}

	// With an admin PIN set, a missing or wrong PIN changes nothing.
	if err := familySvc.SetAdminPin(ctx, alice, h.ID, "2468", ""); err != nil {
		t.Fatalf("set admin pin: %v", err)
	}
	if _, _, _, _, err := quests.Approve(ctx, alice, h.ID, comp2ID, ""); !errors.Is(err, app.ErrAdminPinRequired) {
		t.Errorf("approve without admin pin: %v, want ErrAdminPinRequired", err)
	}
	if _, _, _, _, err := quests.Approve(ctx, alice, h.ID, comp2ID, "0000"); !errors.Is(err, app.ErrWrongPIN) {
		t.Errorf("approve with wrong admin pin: %v, want ErrWrongPIN", err)
	}
	if _, err := quests.Reject(ctx, alice, h.ID, comp2ID, "0000"); !errors.Is(err, app.ErrWrongPIN) {
		t.Errorf("reject with wrong admin pin: %v, want ErrWrongPIN", err)
	}
	if _, err := quests.Reject(ctx, alice, h.ID, comp2ID, ""); !errors.Is(err, app.ErrAdminPinRequired) {
		t.Errorf("reject without admin pin: %v, want ErrAdminPinRequired", err)
	}
	if _, err := quests.ListPending(ctx, alice, h.ID, "0000"); !errors.Is(err, app.ErrWrongPIN) {
		t.Errorf("pending with wrong admin pin: %v, want ErrWrongPIN", err)
	}
	if p := points(ben.ID); p != 0 {
		t.Errorf("points after refused approvals: %d, want 0", p)
	}

	// Transaction atomicity: A failure after completion update rolls back both:
	// a trigger makes the points credit fail, so completion is still pending with no points.
	if _, err := pool.Exec(ctx, `CREATE FUNCTION test_fail_points() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'points credit failed'; END $$`); err != nil {
		t.Fatalf("create trigger function: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS test_fail_points() CASCADE`) })
	if _, err := pool.Exec(ctx, `CREATE TRIGGER test_fail_points BEFORE UPDATE OF points ON family_members
		FOR EACH ROW WHEN (NEW.id = '`+ben.ID.String()+`') EXECUTE FUNCTION test_fail_points()`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if _, _, _, _, err := quests.Approve(ctx, alice, h.ID, comp2ID, "2468"); err == nil {
		t.Fatal("approve succeeded although the points credit failed")
	}
	if _, err := pool.Exec(ctx, `DROP FUNCTION test_fail_points() CASCADE`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	if len(pending("2468")) != 1 {
		t.Error("completion was not kept pending after failed approval")
	}
	if p := points(ben.ID); p != 0 {
		t.Errorf("points after a failed approval: %d, want 0", p)
	}
	if got := awards(ben.ID); len(got) != 0 {
		t.Errorf("a failed approval left history entries: %+v", got)
	}

	// CLM-1: N goroutines approve one completion at once: exactly one credits points,
	// N-1 get ErrNotFound.
	const N = 5
	start := make(chan struct{})
	type result struct {
		comp   app.Completion
		member db.FamilyMember
		err    error
	}
	results := make(chan result, N)
	for range N {
		go func() {
			<-start
			c, m, _, _, err := quests.Approve(ctx, alice, h.ID, comp2ID, "2468")
			results <- result{c, m, err}
		}()
	}
	close(start)
	var wins, notFound int
	for range N {
		r := <-results
		switch {
		case r.err == nil:
			wins++
			if r.member.ID != ben.ID || r.member.Points != 7 {
				t.Errorf("credited member: %+v, want Ben with 7 points", r.member)
			}
			if r.comp.ID != comp2ID || r.comp.Status != "approved" || r.comp.ApprovedAt == nil {
				t.Errorf("approved completion: %+v", r.comp)
			}
		case errors.Is(r.err, app.ErrNotFound):
			notFound++
		default:
			t.Errorf("concurrent approve: %v", r.err)
		}
	}
	if wins != 1 || notFound != N-1 {
		t.Errorf("concurrent approvals: %d won, %d not found; want 1 and %d", wins, notFound, N-1)
	}
	if st, by := completionStatusBy(t, pool, comp2ID); st != "approved" || by == nil || *by != alice {
		t.Errorf("after approve: status %q status_by %v, want approved by %v", st, by, alice)
	}
	if p := points(ben.ID); p != 7 {
		t.Errorf("Ben's points after approval: %d, want 7", p)
	}
	// Approving again credits nothing more.
	if _, _, _, _, err := quests.Approve(ctx, alice, h.ID, comp2ID, "2468"); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("repeat approve: %v, want ErrNotFound", err)
	}
	if p := points(ben.ID); p != 7 {
		t.Errorf("Ben's points after repeat approve: %d, want 7", p)
	}
	// The concurrent and repeated approvals wrote exactly one history entry,
	// for the credited points, earned at the completion's approval time.
	benAwards := awards(ben.ID)
	if len(benAwards) != 1 {
		t.Fatalf("Ben's history after approval: %d entries, want 1: %+v", len(benAwards), benAwards)
	}
	var markedDoneAt, approvedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT done_at, approved_at FROM quest_completions WHERE id = $1`, comp2ID).Scan(&markedDoneAt, &approvedAt); err != nil {
		t.Fatalf("read completion timestamps: %v", err)
	}
	if approvedAt.Equal(markedDoneAt) {
		t.Fatalf("approved_at %v should differ from done_at %v", approvedAt, markedDoneAt)
	}
	if a := benAwards[0]; a.HouseholdID != h.ID || a.MemberID != ben.ID || a.Kind != "quest" || a.Reason != "Mow the lawn" ||
		a.Points != 7 || !a.EarnedAt.Valid || !a.EarnedAt.Time.Equal(approvedAt) || a.EarnedAt.Time.Equal(markedDoneAt) {
		t.Errorf("Ben's history entry: %+v, want quest 'Mow the lawn' 7 points earned at approved_at %v (not done_at %v)", a, approvedAt, markedDoneAt)
	}
	if len(pending("2468")) != 0 {
		t.Error("approved completion is still waiting")
	}

	// Clear admin PIN for multi-day and combo tests.
	if err := familySvc.ClearAdminPin(ctx, alice, h.ID, "2468"); err != nil {
		t.Fatalf("clear admin pin: %v", err)
	}

	// CLM-3 & CLM-4: Four rounds of accept + mark done on days 1, 2, 3, 4 with no approval
	// in between; each mark done adds a distinct pending completion; approving all 4 credits 4x.
	chicagoTZ, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("load America/Chicago: %v", err)
	}
	nowChicago := time.Now().In(chicagoTZ)
	var markedTimes []time.Time
	for day := 1; day <= 4; day++ {
		// Ensure quest is available to accept
		if _, err := pool.Exec(ctx, `UPDATE household_quests SET available_at = NOW() - interval '1 minute' WHERE id = $1`, quest.ID); err != nil {
			t.Fatalf("make quest available: %v", err)
		}
		if _, err := quests.Accept(ctx, alice, h.ID, quest.ID, asBen); err != nil {
			t.Fatalf("round %d accept: %v", day, err)
		}
		doneAtTime := time.Date(nowChicago.Year(), nowChicago.Month(), nowChicago.Day()-(5-day), 10, 0, 0, 0, chicagoTZ)
		markedTimes = append(markedTimes, doneAtTime)

		if _, err := quests.MarkDone(ctx, alice, h.ID, quest.ID, asBen); err != nil {
			t.Fatalf("round %d mark done: %v", day, err)
		}
		// Back-date this completion's done_at to day N
		if _, err := pool.Exec(ctx, `
			UPDATE quest_completions
			SET done_at = $2
			WHERE id = (SELECT id FROM quest_completions WHERE quest_id = $1 AND status = 'pending' ORDER BY done_at DESC, id DESC LIMIT 1)
		`, quest.ID, doneAtTime); err != nil {
			t.Fatalf("back-date completion: %v", err)
		}
	}
	// Assert CLM-3: 4 pending completions, distinct done_at, no points moved (still 7 from earlier approval).
	rows4 := pending("")
	if len(rows4) != 4 {
		t.Fatalf("pending completions count = %d, want 4", len(rows4))
	}
	doneAtSeen := map[string]bool{}
	for i, r := range rows4 {
		if doneAtSeen[r.DoneAt.String()] {
			t.Errorf("duplicate done_at in pending: %v", r.DoneAt)
		}
		doneAtSeen[r.DoneAt.String()] = true
		if i > 0 && !r.DoneAt.After(rows4[i-1].DoneAt) && !r.DoneAt.Equal(rows4[i-1].DoneAt) {
			t.Errorf("pending not ordered by done_at ASC: %v before %v", rows4[i-1].DoneAt, r.DoneAt)
		}
	}
	if p := points(ben.ID); p != 7 {
		t.Errorf("points during 4 pending completions: %d, want 7", p)
	}

	// Assert CLM-4: Admin approves all four: member gains 4 * 7 = 28 points (total 35),
	// each completion's done_at equals marked time, quest available_at/completed_at unchanged.
	beforeQuest := get()
	for _, r := range rows4 {
		approvedComp, mem, _, _, err := quests.Approve(ctx, alice, h.ID, r.ID, "")
		if err != nil {
			t.Fatalf("approve completion %s: %v", r.ID, err)
		}
		if approvedComp.Status != "approved" || approvedComp.ApprovedAt == nil {
			t.Errorf("approved completion status: %+v", approvedComp)
		}
		if !approvedComp.DoneAt.Equal(r.DoneAt) {
			t.Errorf("completion done_at changed on approval: got %v, want %v", approvedComp.DoneAt, r.DoneAt)
		}
		var storedDoneAt time.Time
		if err := pool.QueryRow(ctx, `SELECT done_at FROM quest_completions WHERE id = $1`, r.ID).Scan(&storedDoneAt); err != nil || !storedDoneAt.Equal(r.DoneAt) {
			t.Errorf("stored done_at: %v %v, want %v", storedDoneAt, err, r.DoneAt)
		}
		_ = mem
	}
	if p := points(ben.ID); p != 35 {
		t.Errorf("points after approving all 4: %d, want 35", p)
	}
	afterQuest := get()
	if !afterQuest.AvailableAt.Time.Equal(beforeQuest.AvailableAt.Time) ||
		!afterQuest.CompletedAt.Time.Equal(beforeQuest.CompletedAt.Time) {
		t.Errorf("quest times changed by approval: before %v %v, after %v %v",
			beforeQuest.AvailableAt, beforeQuest.CompletedAt, afterQuest.AvailableAt, afterQuest.CompletedAt)
	}
	if len(pending("")) != 0 {
		t.Error("pending list not empty after all approved")
	}

	// CLM-16: a shareable quest with a teamwork bonus that was never shared
	// has one recorded member, who gets the full points and no teamwork bonus,
	// exactly like a quest that is not shareable.
	soloShareable, err := quests.Create(ctx, alice, h.ID, app.QuestInput{
		Name: "Wash the car", Points: num(100), Shareable: true, TeamworkBonus: num(20),
	}, "")
	if err != nil {
		t.Fatalf("create shareable quest: %v", err)
	}
	if !soloShareable.Shareable || soloShareable.TeamworkBonus != 20 {
		t.Fatalf("shareable quest stored as %+v", soloShareable.HouseholdQuest)
	}
	if _, err := quests.Accept(ctx, alice, h.ID, soloShareable.ID, asBen); err != nil {
		t.Fatalf("accept shareable quest: %v", err)
	}
	if _, err := quests.MarkDone(ctx, alice, h.ID, soloShareable.ID, asBen); err != nil {
		t.Fatalf("mark shareable quest done: %v", err)
	}
	soloRows := pending("")
	if len(soloRows) != 1 || soloRows[0].QuestID != soloShareable.ID || soloRows[0].MemberID != ben.ID ||
		soloRows[0].MemberName != "Ben" || soloRows[0].Points != 100 {
		t.Fatalf("pending unshared shareable completion: %+v", soloRows)
	}
	if m := soloRows[0].Members; len(m) != 1 || m[0].MemberID != ben.ID || m[0].Name != "Ben" || m[0].Award != 100 ||
		soloRows[0].TeamworkBonus != 0 {
		t.Errorf("pending unshared shareable members: %+v bonus %d, want Ben alone with 100 and no bonus", m, soloRows[0].TeamworkBonus)
	}
	benBeforeSolo := points(ben.ID)
	annBeforeSolo := points(ann.ID)
	soloComp, soloMember, soloBonuses, soloApproved, err := quests.Approve(ctx, alice, h.ID, soloRows[0].ID, "")
	if err != nil {
		t.Fatalf("approve unshared shareable completion: %v", err)
	}
	if len(soloApproved) != 1 || soloApproved[0].Member.ID != ben.ID || soloApproved[0].PointsAwarded != 100 ||
		soloApproved[0].TeamworkBonus != 0 {
		t.Errorf("approved members of unshared shareable completion: %+v, want Ben alone with 100 and no bonus", soloApproved)
	}
	if soloComp.Status != "approved" || soloComp.MemberID == nil || *soloComp.MemberID != ben.ID {
		t.Errorf("approved unshared shareable completion: %+v", soloComp)
	}
	if len(soloBonuses) != 0 {
		t.Errorf("combo bonuses for unshared shareable completion: %+v, want none", soloBonuses)
	}
	// Full 100 points, not 100 + 20 and not a split.
	if soloMember.ID != ben.ID || soloMember.Points != benBeforeSolo+100 {
		t.Errorf("credited member: %+v, want Ben with %d points", soloMember, benBeforeSolo+100)
	}
	if p := points(ben.ID); p != benBeforeSolo+100 {
		t.Errorf("Ben's points after unshared shareable approval: %d, want %d", p, benBeforeSolo+100)
	}
	if p := points(ann.ID); p != annBeforeSolo {
		t.Errorf("Ann's points moved on Ben's approval: %d, want %d", p, annBeforeSolo)
	}
	if _, _, _, _, err := quests.Approve(ctx, alice, h.ID, soloRows[0].ID, ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("repeat approve unshared shareable: %v, want ErrNotFound", err)
	}
	if p := points(ben.ID); p != benBeforeSolo+100 {
		t.Errorf("Ben's points after repeat approve: %d, want %d", p, benBeforeSolo+100)
	}

	// The CLM-16 case above credited Ben 100 points; the reject checks below
	// compare against the balance the earlier approvals left (35).
	if _, err := pool.Exec(ctx, `UPDATE family_members SET points = 35 WHERE id = $1`, ben.ID); err != nil {
		t.Fatalf("reset Ben's balance after the unshared shareable case: %v", err)
	}

	// CLM-5: Reject latest vs earlier:
	// Two completions: reject earlier -> available_at unchanged.
	// Reject latest (quest.completed_at = done_at) -> available_at <= now, QuestAvailable true.
	// Make quest available first
	if _, err := pool.Exec(ctx, `UPDATE household_quests SET available_at = NOW() - interval '1 minute' WHERE id = $1`, quest.ID); err != nil {
		t.Fatalf("make quest available: %v", err)
	}
	// Completion 1 (earlier)
	if _, err := quests.Accept(ctx, alice, h.ID, quest.ID, asBen); err != nil {
		t.Fatalf("accept c1: %v", err)
	}
	if _, err := quests.MarkDone(ctx, alice, h.ID, quest.ID, asBen); err != nil {
		t.Fatalf("mark done c1: %v", err)
	}
	c1Rows := pending("")
	c1ID := c1Rows[0].ID
	c1Time := time.Now().Add(-2 * time.Hour)
	if _, err := pool.Exec(ctx, `UPDATE quest_completions SET done_at = $2 WHERE id = $1`, c1ID, c1Time); err != nil {
		t.Fatalf("backdate c1: %v", err)
	}

	// Completion 2 (latest)
	if _, err := pool.Exec(ctx, `UPDATE household_quests SET available_at = NOW() - interval '1 minute' WHERE id = $1`, quest.ID); err != nil {
		t.Fatalf("make quest available for c2: %v", err)
	}
	if _, err := quests.Accept(ctx, alice, h.ID, quest.ID, asBen); err != nil {
		t.Fatalf("accept c2: %v", err)
	}
	c2DoneView, err := quests.MarkDone(ctx, alice, h.ID, quest.ID, asBen)
	if err != nil {
		t.Fatalf("mark done c2: %v", err)
	}
	c2Rows := pending("")
	if len(c2Rows) != 2 {
		t.Fatalf("pending completions count = %d, want 2", len(c2Rows))
	}
	c2ID := c2Rows[1].ID // newer one
	futureAvail := c2DoneView.AvailableAt.Time
	if !futureAvail.After(time.Now()) {
		t.Fatalf("c2 available_at %v not in future", futureAvail)
	}

	// Reject earlier (c1): available_at unchanged!
	if _, err := quests.Reject(ctx, alice, h.ID, c1ID, ""); err != nil {
		t.Fatalf("reject c1: %v", err)
	}
	afterC1Reject := get()
	if !afterC1Reject.AvailableAt.Time.Equal(futureAvail) {
		t.Errorf("rejecting earlier completion changed available_at: got %v, want %v", afterC1Reject.AvailableAt.Time, futureAvail)
	}
	if app.QuestAvailable(afterC1Reject.HouseholdQuest, time.Now()) {
		t.Error("quest became available when earlier completion was rejected")
	}
	remPending := pending("")
	if len(remPending) != 1 || remPending[0].ID != c2ID {
		t.Errorf("remaining pending after c1 reject: %+v", remPending)
	}

	// Reject latest (c2): cancels running cooldown, available_at <= now, QuestAvailable true!
	if _, err := quests.Reject(ctx, alice, h.ID, c2ID, ""); err != nil {
		t.Fatalf("reject c2: %v", err)
	}
	afterC2Reject := get()
	if !app.QuestAvailable(afterC2Reject.HouseholdQuest, time.Now()) {
		t.Errorf("quest not available after latest completion rejected: available_at %v", afterC2Reject.AvailableAt)
	}
	if p := points(ben.ID); p != 35 {
		t.Errorf("points changed on reject: %d, want 35", p)
	}
	if len(pending("")) != 0 {
		t.Error("pending list not empty after c2 rejected")
	}
	if _, err := quests.Reject(ctx, alice, h.ID, c2ID, ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("repeat reject c2: %v, want ErrNotFound", err)
	}

	questApprovalCombos(t, questApprovalEnv{
		pool: pool, quests: quests, combos: combos, alice: alice, h: h, ann: ann, quest: quest,
		asAnn: asAnn, points: points, pending: pending,
	})
}
