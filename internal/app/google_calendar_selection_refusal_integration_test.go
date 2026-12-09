//go:build integration

package app_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// A refusal of the household's calendar is stored on the selection under the
// setter's current credential: the first cause stays for that credential, a
// later refusal under a replaced credential replaces it, a refusal about a
// calendar that is not the selection is dropped, and a broken connection
// keeps its own cause and gets no selection refusal.
func TestIntegration_SelectionRefusalFirstCauseAndReplacedCredential(t *testing.T) {
	t.Run("first cause wins, then a newer credential replaces it", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfirst", false)
		h := fx.household("First", "cal-a")
		sel := fx.selectionID(h)
		ctx := calendarCtx(t)
		if err := fx.gc.RecordSelectionRefusal(ctx, sel, fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", 404); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("first 404", h, app.CauseCalendarNotFound)
		if err := fx.gc.RecordSelectionRefusal(ctx, sel, fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", 403); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a 403 after the 404 under one credential", h, app.CauseCalendarNotFound)
		fx.requireClean("a selection refusal never marks the connection")

		old := fx.row().RefreshTokenEnc
		fx.connect("access2", "refresh2", false)
		// A late answer for the replaced credential is dropped, not recorded.
		if err := fx.gc.RecordSelectionRefusal(ctx, sel, fx.user.ID, old, "family_calendar", 403); err != nil {
			t.Fatal(err)
		}
		cause, _, cred, _ := fx.selection(h)
		if cause == nil || *cause != app.CauseCalendarNotFound || string(cred) != string(app.CredentialFingerprint(old)) {
			t.Errorf("a late refusal of the replaced credential changed the selection to %v/%x", cause, cred)
		}
		// The current credential's refusal replaces the one held under the old.
		if err := fx.gc.RecordSelectionRefusal(ctx, sel, fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", 403); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a refusal of the current credential over a replaced one", h, app.CauseCalendarForbidden)
		// A good call with the replaced credential clears nothing.
		if err := fx.gc.ClearSelectionRefusal(ctx, sel, old); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a good call of the replaced credential", h, app.CauseCalendarForbidden)
		if err := fx.gc.ClearSelectionRefusal(ctx, sel, fx.row().RefreshTokenEnc); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a good call of the current credential", h, "")
	})
	t.Run("a refusal about a replaced selection is dropped", func(t *testing.T) {
		fx := newRefusalFixture(t, "selother", false)
		h := fx.household("Other", "cal-a")
		old := fx.selectionID(h)
		if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-b"); err != nil {
			t.Fatal(err)
		}
		if err := fx.gc.RecordSelectionRefusal(calendarCtx(t), old, fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", 404); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a refusal about the cal-a selection after Set to cal-b", h, "")
		if err := fx.gc.RecordSelectionRefusal(calendarCtx(t), uuid.New(), fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", 404); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a refusal about a selection that never existed", h, "")
	})
	t.Run("a broken connection keeps its cause and gets no selection refusal", func(t *testing.T) {
		fx := newRefusalFixture(t, "selbroken", false)
		h := fx.household("Broken", "cal-a")
		sel := fx.selectionID(h)
		fx.markBroken()
		ctx := calendarCtx(t)
		for _, status := range []int{403, 404} {
			if err := fx.gc.RecordSelectionRefusal(ctx, sel, fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", status); err != nil {
				t.Fatal(err)
			}
		}
		fx.requireSelection("refusals while the connection is broken", h, "")
		if c := fx.row(); !c.Broken || c.BrokenCause.String != app.CauseRefreshGrantRejected || c.BrokenOwner.String != "connection_owner" {
			t.Errorf("connection = broken %v %+v/%+v, want it kept as refresh_grant_rejected / connection_owner", c.Broken, c.BrokenCause, c.BrokenOwner)
		}
		// A good call that clears a selection refusal never touches the cause.
		if err := fx.gc.ClearSelectionRefusal(ctx, sel, fx.row().RefreshTokenEnc); err != nil {
			t.Fatal(err)
		}
		if c := fx.row(); !c.Broken || c.BrokenCause.String != app.CauseRefreshGrantRejected {
			t.Errorf("a selection clear changed the connection: broken %v %+v", c.Broken, c.BrokenCause)
		}
	})
}

// heldListing starts a listing of h whose Calendar call Google holds open
// (bounded), runs during while it is open, then releases it and returns the
// listing's answer.
func (fx *refusalFixture) heldListing(h uuid.UUID, during func()) (app.HouseholdEntries, error) {
	fx.t.Helper()
	hold := &refusalHold{entered: make(chan struct{}), release: make(chan struct{})}
	released := false
	release := func() {
		if !released {
			released = true
			close(hold.release)
		}
	}
	fx.t.Cleanup(release)
	fx.google.set(func(f *refusalGoogle) { f.hold = hold })
	type result struct {
		res app.HouseholdEntries
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := fx.listing(h)
		done <- result{res, err}
	}()
	select {
	case <-hold.entered:
	case <-time.After(10 * time.Second):
		release()
		fx.t.Fatal("the Calendar call never started")
	}
	during()
	release()
	select {
	case r := <-done:
		return r.res, r.err
	case <-time.After(10 * time.Second):
		fx.t.Fatal("the listing never returned")
		return app.HouseholdEntries{}, nil
	}
}

// A refusal about a calendar that stopped being the household's selection
// while the listing was in flight records nothing; the household's next
// refusal is recorded and its next good listing clears it. A re-pick of the
// same calendar keeps the selection, so a late refusal about it lands on it.
func TestIntegration_CalendarRefusalAfterSelectionChangedRecordsNothing(t *testing.T) {
	// After a change of selection to cal-b: B's 403 is recorded, then cleared
	// by B's next good listing.
	nextRefusalCycle := func(t *testing.T, fx *refusalFixture, h uuid.UUID) {
		t.Helper()
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-b"] = 403 })
		if res, err := fx.listing(h); err != nil || res.Status != app.FamilyCalendarBroken {
			t.Fatalf("listing of B = %+v, %v, want broken", res, err)
		}
		fx.requireSelection("B's 403", h, app.CauseCalendarForbidden)
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-b"] = 0 })
		if res, err := fx.listing(h); err != nil || res.Status != app.FamilyCalendarOK {
			t.Fatalf("good listing of B = %+v, %v, want ok", res, err)
		}
		fx.requireSelection("B's good listing", h, "")
	}
	setup := func(t *testing.T, prefix string) (*refusalFixture, uuid.UUID) {
		fx := newRefusalFixture(t, prefix, false)
		h := fx.household("Race", "cal-a")
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 404 })
		return fx, h
	}
	expectBroken := func(t *testing.T, res app.HouseholdEntries, err error) {
		t.Helper()
		if err != nil || res.Status != app.FamilyCalendarBroken {
			t.Errorf("held listing answered %+v, %v, want what it saw: broken", res, err)
		}
	}

	t.Run("Set to another calendar", func(t *testing.T) {
		fx, h := setup(t, "selraceset")
		res, err := fx.heldListing(h, func() {
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-b"); err != nil {
				t.Errorf("Set cal-b: %v", err)
			}
		})
		expectBroken(t, res, err)
		fx.requireSelection("late 404 about A after Set to B", h, "")
		if got := fx.calendarOf(h); got != "cal-b" {
			t.Errorf("selected calendar = %s, want cal-b", got)
		}
		nextRefusalCycle(t, fx, h)
	})
	t.Run("Clear", func(t *testing.T) {
		fx, h := setup(t, "selraceclear")
		res, err := fx.heldListing(h, func() {
			if err := fx.fam.Clear(calendarCtx(t), fx.user.ID, h); err != nil {
				t.Errorf("Clear: %v", err)
			}
		})
		expectBroken(t, res, err)
		fx.requireSelection("late 404 about A after Clear", h, "none")
		if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-b"); err != nil {
			t.Fatalf("Set cal-b: %v", err)
		}
		fx.requireSelection("new selection after a Clear", h, "")
		nextRefusalCycle(t, fx, h)
	})
	t.Run("household delete", func(t *testing.T) {
		fx, h := setup(t, "selracedelete")
		other := fx.household("Other", "cal-b")
		res, err := fx.heldListing(h, func() {
			if err := app.NewHouseholdService(db.New(fx.pool), fx.pool).Delete(calendarCtx(t), fx.user.ID, h); err != nil {
				t.Errorf("Delete household: %v", err)
			}
		})
		expectBroken(t, res, err)
		fx.requireSelection("late 404 after the household was deleted", h, "none")
		var anyRefusal int
		if err := fx.pool.QueryRow(calendarCtx(t), `SELECT count(*) FROM household_calendars WHERE set_by = $1 AND refusal_cause IS NOT NULL`, fx.user.ID).Scan(&anyRefusal); err != nil || anyRefusal != 0 {
			t.Errorf("selections of the setter with a refusal = %d (%v), want none", anyRefusal, err)
		}
		fx.requireSelection("the setter's other household", other, "")
	})
	t.Run("same-calendar re-pick", func(t *testing.T) {
		fx, h := setup(t, "selracerepick")
		res, err := fx.heldListing(h, func() {
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-a"); err != nil {
				t.Errorf("Set cal-a again: %v", err)
			}
		})
		expectBroken(t, res, err)
		// The re-pick kept the selection row, so a late refusal about the
		// same calendar lands on the fresh selection: expected.
		fx.requireSelection("late 404 about A after a re-pick of A", h, app.CauseCalendarNotFound)
		// A good listing of the same calendar then clears it.
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 0 })
		if res, err := fx.listing(h); err != nil || res.Status != app.FamilyCalendarOK {
			t.Fatalf("good listing = %+v, %v", res, err)
		}
		fx.requireSelection("good listing after the re-pick", h, "")
	})
	// A -> B -> A through the upsert, and Clear then re-select A, are both a
	// new selection to a call about the first A.
	t.Run("A to B to A", func(t *testing.T) {
		fx, h := setup(t, "selraceaba")
		res, err := fx.heldListing(h, func() {
			for _, cal := range []string{"cal-b", "cal-a"} {
				if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, cal); err != nil {
					t.Errorf("Set %s: %v", cal, err)
				}
			}
		})
		expectBroken(t, res, err)
		fx.requireSelection("late 404 about the first A after A to B to A", h, "")
		if got := fx.calendarOf(h); got != "cal-a" {
			t.Errorf("selected calendar = %s, want cal-a again", got)
		}
	})
	t.Run("Clear then re-select A", func(t *testing.T) {
		fx, h := setup(t, "selraceclearreselect")
		res, err := fx.heldListing(h, func() {
			if err := fx.fam.Clear(calendarCtx(t), fx.user.ID, h); err != nil {
				t.Errorf("Clear: %v", err)
			}
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-a"); err != nil {
				t.Errorf("Set cal-a again: %v", err)
			}
		})
		expectBroken(t, res, err)
		fx.requireSelection("late 404 about the first A after Clear and re-select", h, "")
	})
	// The access-role lookup of a tag change, held at Google while the
	// selection changes underneath it.
	for _, tc := range []struct {
		name   string
		during func(t *testing.T, fx *refusalFixture, h uuid.UUID)
		want   string
	}{
		{"Set to another calendar", func(t *testing.T, fx *refusalFixture, h uuid.UUID) {
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-b"); err != nil {
				t.Errorf("Set cal-b: %v", err)
			}
		}, ""},
		{"Clear then re-select A", func(t *testing.T, fx *refusalFixture, h uuid.UUID) {
			if err := fx.fam.Clear(calendarCtx(t), fx.user.ID, h); err != nil {
				t.Errorf("Clear: %v", err)
			}
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-a"); err != nil {
				t.Errorf("Set cal-a again: %v", err)
			}
		}, ""},
		{"A to B to A", func(t *testing.T, fx *refusalFixture, h uuid.UUID) {
			for _, cal := range []string{"cal-b", "cal-a"} {
				if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, cal); err != nil {
					t.Errorf("Set %s: %v", cal, err)
				}
			}
		}, ""},
		{"same-calendar re-pick", func(t *testing.T, fx *refusalFixture, h uuid.UUID) {
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-a"); err != nil {
				t.Errorf("Set cal-a again: %v", err)
			}
		}, app.CauseCalendarNotFound},
	} {
		t.Run("access-role lookup "+tc.name, func(t *testing.T) {
			fx, h := setup(t, "selraceaccess"+strings.ToLower(strings.ReplaceAll(tc.name, " ", "")))
			fx.google.set(func(f *refusalGoogle) { f.calGetStatus = 404 })
			hold := &refusalHold{entered: make(chan struct{}), release: make(chan struct{})}
			fx.google.set(func(f *refusalGoogle) { f.getHold = hold })
			var once sync.Once
			release := func() { once.Do(func() { close(hold.release) }) }
			t.Cleanup(release)
			// The tag request starts first and is parked at the lookup; its
			// own deadline bounds it.
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := fx.fam.SetEntryTags(ctx, fx.user.ID, h, "e1", nil)
				done <- err
			}()
			select {
			case <-hold.entered:
			case <-time.After(10 * time.Second):
				release()
				t.Fatal("the access-role lookup never started")
			}
			tc.during(t, fx, h)
			release()
			select {
			case err := <-done:
				if !errors.Is(err, app.ErrEntryGone) {
					t.Errorf("tag = %v, want entry gone as before", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the tag request never returned")
			}
			fx.requireSelection("lookup 404 held across: "+tc.name, h, tc.want)
			fx.requireClean("a selection refusal never marks the connection")
		})
	}
	t.Run("access-role lookup on the current selection", func(t *testing.T) {
		fx, h := setup(t, "selraceaccesscur")
		fx.google.set(func(f *refusalGoogle) { f.calGetStatus = 404; f.eventsStatus["cal-a"] = 0 })
		if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-b"); err != nil {
			t.Fatal(err)
		}
		_, err := fx.fam.SetEntryTags(calendarCtx(t), fx.user.ID, h, "e1", nil)
		if !errors.Is(err, app.ErrEntryGone) {
			t.Fatalf("tag = %v, want entry gone as before", err)
		}
		fx.requireSelection("lookup 404 on the current selection", h, app.CauseCalendarNotFound)
	})
}

// A reconnect clears the member's broken flag, cause and owner and the
// refusals on all of their selections, and no one else's.
func TestIntegration_ReconnectClearsSelectionRefusals(t *testing.T) {
	fx := newRefusalFixture(t, "selreconnect", false)
	h1 := fx.household("One", "cal-a")
	h2 := fx.household("Two", "cal-b")
	bystander := newRefusalFixture(t, "selbystander", false)
	hb := bystander.household("Bystander", "cal-a")
	fx.seedRefusal(h1, app.CauseCalendarNotFound)
	fx.seedRefusal(h2, app.CauseCalendarForbidden)
	bystander.seedRefusal(hb, app.CauseCalendarNotFound)
	fx.markBroken()

	if _, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	fx.requireClean("after the reconnect")
	fx.requireSelection("household one after a reconnect", h1, "")
	fx.requireSelection("household two after a reconnect", h2, "")
	bystander.requireSelection("another member's selection", hb, app.CauseCalendarNotFound)
}

// When the database write that records or clears a selection refusal fails,
// the caller gets an error on every path and the rows stay as they were; on
// Connect the connection write has already committed, the selection rows stay
// as they were, and a second Connect clears them.
func TestIntegration_SelectionRefusalWriteFailureReachesCallers(t *testing.T) {
	t.Run("listing 404 record", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfaillist", false)
		h := fx.household("L", "cal-a")
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 404 })
		failSelectionWrites(t, fx.pool, fx.user.ID)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing write, want an error", res)
		}
		fx.requireSelection("after a failed record", h, "")
		fx.requireClean("after a failed record")
	})
	t.Run("access-role lookup 403 record", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfailtag", false)
		h := fx.household("T", "cal-a")
		fx.google.set(func(f *refusalGoogle) { f.calGetStatus = 403 })
		failSelectionWrites(t, fx.pool, fx.user.ID)
		_, err := fx.fam.SetEntryTags(calendarCtx(t), fx.user.ID, h, "e1", nil)
		if err == nil || errors.Is(err, app.ErrForbidden) {
			t.Fatalf("tag = %v, want the write failure, not the answer a Google 403 gets", err)
		}
		fx.requireSelection("after a failed record", h, "")
	})
	t.Run("clear after a good listing", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfailclear", false)
		h := fx.household("C", "cal-a")
		fx.seedRefusal(h, app.CauseCalendarNotFound)
		failSelectionWrites(t, fx.pool, fx.user.ID)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("good listing = %+v with a failing clear, want an error", res)
		}
		fx.requireSelection("after a failed clear", h, app.CauseCalendarNotFound)
	})
	t.Run("token refusals still reach Status and ListMyCalendars and Connect", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfailconn", false)
		h := fx.household("K", "cal-a")
		fx.seedRefusal(h, app.CauseCalendarForbidden)
		fx.connect("access", "refresh", true)
		fx.seedRefusal(h, app.CauseCalendarForbidden)
		fx.google.set(func(f *refusalGoogle) { f.refreshDenied = true })
		failRecordWrites(t, fx.pool, fx.user.ID)
		if _, err := fx.gc.Status(calendarCtx(t), fx.user.ID); err == nil {
			t.Error("Status with a failing mark returned no error")
		}
		if _, err := fx.fam.ListMyCalendars(calendarCtx(t), fx.user.ID); err == nil {
			t.Error("ListMyCalendars with a failing mark returned no error")
		}
		fx.requireSelection("selection after failed connection writes", h, app.CauseCalendarForbidden)
	})
	t.Run("Connect's selection clear is all or nothing", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfailconnect", false)
		h1 := fx.household("X", "cal-a")
		h2 := fx.household("Z", "cal-b")
		fx.seedRefusal(h1, app.CauseCalendarNotFound)
		fx.seedRefusal(h2, app.CauseCalendarForbidden)
		fx.markBroken()
		// Only the second selection's clear fails: the first one's would have
		// taken effect by then if the clears were separate statements.
		failSelectionWriteOf(t, fx.pool, fx.selectionID(h2))
		before := fx.row()
		sel1Before, sel2Before := fx.selectionRow(h1), fx.selectionRow(h2)
		if _, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err == nil {
			t.Fatal("Connect with a failing selection clear returned no error")
		}
		// The reconnect committed: new tokens, healthy, no cause.
		c := fx.row()
		if c.Broken || c.BrokenCause.Valid || c.BrokenOwner.Valid || string(c.RefreshTokenEnc) == string(before.RefreshTokenEnc) {
			t.Errorf("connection after Connect = broken %v %+v/%+v, want reconnected and healthy", c.Broken, c.BrokenCause, c.BrokenOwner)
		}
		// Neither selection changed: the failed clear is all or nothing.
		if got := fx.selectionRow(h1); got != sel1Before {
			t.Errorf("first selection changed by a failed clear:\n before %s\n after  %s", sel1Before, got)
		}
		if got := fx.selectionRow(h2); got != sel2Before {
			t.Errorf("second selection changed by a failed clear:\n before %s\n after  %s", sel2Before, got)
		}
		// Once writes work again a second Connect clears both.
		if _, err := fx.pool.Exec(calendarCtx(t), `DROP TRIGGER fail_selone_`+strings.ReplaceAll(fx.selectionID(h2).String(), "-", "")+` ON household_calendars`); err != nil {
			t.Fatalf("drop trigger: %v", err)
		}
		if _, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err != nil {
			t.Fatalf("second Connect: %v", err)
		}
		fx.requireSelection("first selection after the second Connect", h1, "")
		fx.requireSelection("second selection after the second Connect", h2, "")
	})
	t.Run("Connect's connection write", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfailconnectconn", false)
		h := fx.household("Y", "cal-a")
		fx.seedRefusal(h, app.CauseCalendarNotFound)
		fx.markBroken()
		failRecordWrites(t, fx.pool, fx.user.ID)
		before := fx.row()
		if _, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err == nil {
			t.Fatal("Connect with a failing connection write returned no error")
		}
		if c := fx.row(); !c.Broken || string(c.RefreshTokenEnc) != string(before.RefreshTokenEnc) {
			t.Errorf("a failed reconnect changed the connection: broken %v", c.Broken)
		}
		fx.requireSelection("a failed reconnect", h, app.CauseCalendarNotFound)
	})
}

// Deleting a household removes its selection and with it the refusal, by the
// ON DELETE CASCADE of household_calendars (migration 000007): no statement
// and no lock of its own. The setter's connection and another household's
// selection refusal are untouched.
func TestIntegration_HouseholdDeleteRemovesSelectionRefusal(t *testing.T) {
	fx := newRefusalFixture(t, "seldelete", false)
	h1 := fx.household("Gone", "cal-a")
	h2 := fx.household("Kept", "cal-b")
	fx.seedRefusal(h1, app.CauseCalendarNotFound)
	fx.seedRefusal(h2, app.CauseCalendarForbidden)
	connBefore := fx.row()

	if err := app.NewHouseholdService(db.New(fx.pool), fx.pool).Delete(calendarCtx(t), fx.user.ID, h1); err != nil {
		t.Fatalf("Delete household: %v", err)
	}
	fx.requireSelection("the deleted household", h1, "none")
	var n int
	if err := fx.pool.QueryRow(calendarCtx(t), `SELECT count(*) FROM household_calendars WHERE calendar_id = 'cal-a' AND set_by = $1`, fx.user.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows about the deleted household's calendar = %d (%v), want none", n, err)
	}
	fx.requireSelection("another household's refusal", h2, app.CauseCalendarForbidden)
	if c := fx.row(); c.Broken != connBefore.Broken || string(c.RefreshTokenEnc) != string(connBefore.RefreshTokenEnc) || c.BrokenCause != connBefore.BrokenCause {
		t.Errorf("the setter's connection changed: %+v", c)
	}
}

// A good listing and a Set of one household touch only that household's
// selection, even when another household of the same setter selected the same
// calendar id.
func TestIntegration_SelectionClearTouchesOnlyItsHousehold(t *testing.T) {
	fx := newRefusalFixture(t, "selown", false)
	h1 := fx.household("One", "cal-a")
	h2 := fx.household("Two", "cal-a")
	fx.seedRefusal(h1, app.CauseCalendarNotFound)
	fx.seedRefusal(h2, app.CauseCalendarNotFound)

	if res, err := fx.listing(h1); err != nil || res.Status != app.FamilyCalendarOK {
		t.Fatalf("listing h1 = %+v, %v", res, err)
	}
	fx.requireSelection("h1 after its good listing", h1, "")
	fx.requireSelection("h2 after h1's good listing", h2, app.CauseCalendarNotFound)

	fx.seedRefusal(h1, app.CauseCalendarForbidden)
	if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h1, "cal-b"); err != nil {
		t.Fatalf("Set h1: %v", err)
	}
	fx.requireSelection("h1 after Set", h1, "")
	fx.requireSelection("h2 after h1's Set", h2, app.CauseCalendarNotFound)
	fx.requireClean("a selection clear never touches the connection")
}

// Account deletion locks the selections first (the sole-member household
// cascade) and the connection second (the user delete). Set and Clear take
// no lock of their own and no connection-first lock, so with the deleting
// transaction held open between those two statements, a concurrent Set and
// Clear finish within their deadline with no deadlock once it commits, and
// the account's refusal is gone.
func TestIntegration_AccountDeletionVersusSetAndClear(t *testing.T) {
	for _, name := range []string{"Set", "Clear"} {
		t.Run(name, func(t *testing.T) {
			fx := newRefusalFixture(t, "seldeleteacct"+strings.ToLower(name), false)
			h := fx.household("Acct", "cal-a")
			fx.seedRefusal(h, app.CauseCalendarNotFound)

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			tx, err := fx.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck // already committed on the success path
			qtx := db.New(fx.pool).WithTx(tx)
			// The statements AuthService.DeleteAccount runs, in its order.
			if err := qtx.DeleteSoleMemberHouseholds(ctx, fx.user.ID); err != nil {
				t.Fatalf("delete sole-member households: %v", err)
			}

			done := make(chan error, 1)
			go func() {
				if name == "Set" {
					_, err := fx.fam.Set(ctx, fx.user.ID, h, "cal-b")
					done <- err
					return
				}
				done <- fx.fam.Clear(ctx, fx.user.ID, h)
			}()
			// Wait until the call is blocked on the open transaction.
			blocked := false
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
				var n int
				if err := fx.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
					t.Fatalf("read activity: %v", err)
				}
				if n > 0 {
					blocked = true
					break
				}
			}
			if !blocked {
				t.Error("the call never blocked on the deleting transaction, so the interleaving was not exercised")
			}
			if err := qtx.DeleteUserByID(ctx, fx.user.ID); err != nil {
				t.Fatalf("delete user: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			select {
			case err := <-done:
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
					t.Errorf("%s deadlocked with account deletion: %v", name, err)
				}
				if errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("%s did not finish within its deadline: %v", name, err)
				}
			case <-ctx.Done():
				t.Fatalf("%s did not return within its deadline", name)
			}
			var n int
			if err := fx.pool.QueryRow(context.Background(), `SELECT count(*) FROM household_calendars WHERE set_by = $1`, fx.user.ID).Scan(&n); err != nil || n != 0 {
				t.Errorf("selection rows of the deleted account = %d (%v), want none", n, err)
			}
		})
	}
}
