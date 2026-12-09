//go:build integration

package app_test

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
)

// A 401 on a call made with a credential that a reconnect replaced while the
// call was in flight records nothing on the reconnected row: it is no error
// either. The Calendar call is held open (bounded), the reconnect
// completes, then the old call answers.
func TestIntegration_CalendarRefusalOfReplacedCredentialRecordsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"401 would break the connection", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// An expired token: the call's token is fresh, so a 401 is final.
			fx := newRefusalFixture(t, "calrace", false)
			h := fx.household("Race", "cal-a")
			fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = tc.status })
			fx.connect("access", "refresh", true)
			selBefore := fx.selectionRow(h)

			hold := &refusalHold{entered: make(chan struct{}), release: make(chan struct{})}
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
				close(hold.release)
				t.Fatal("the Calendar call never started")
			}
			// The reconnect lands while the old credential's call is open.
			fx.connect("access2", "refresh2", false)
			close(hold.release)
			var r result
			select {
			case r = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the listing never returned")
			}
			if r.err != nil {
				t.Fatalf("listing returned %v, want a refusal answered as before", r.err)
			}
			if r.res.Status != app.FamilyCalendarBroken {
				t.Errorf("listing status %q, want broken (what the old call saw)", r.res.Status)
			}
			fx.requireClean("after the old credential's refusal")
			if got := fx.selectionRow(h); got != selBefore {
				t.Errorf("the old credential's refusal changed the selection row:\n before %s\n after  %s", selBefore, got)
			}
			want, _ := fx.cipher.Decrypt(fx.row().RefreshTokenEnc)
			if want != "refresh2" {
				t.Errorf("stored refresh token %q, want the reconnect's", want)
			}
		})
	}
}

// A reconnect that sends no refresh token keeps the stored refresh token (the
// normal case after the first consent). The reconnected row must still be a
// different credential to a call that began before it: that call's refusal
// (a 401 on a fresh token, a refusal of the calendar list, a 404 of the
// family calendar) records nothing on the reconnected row and does not
// latch the member out of reconnecting. Each case holds the call open at
// Google (bounded), runs the real Connect with the refresh token omitted,
// then releases the refusal.
func TestIntegration_RefusalAfterReconnectWithoutRefreshTokenRecordsNothing(t *testing.T) {
	// call runs the refused call: it parks at Google on hold, which is
	// installed by arm, and answers once released.
	for _, tc := range []struct {
		name string
		arm  func(f *refusalGoogle, hold *refusalHold)
		call func(fx *refusalFixture, h uuid.UUID) (string, error)
	}{
		{"events listing 401", func(f *refusalGoogle, hold *refusalHold) { f.eventsStatus["cal-a"] = 401; f.hold = hold },
			func(fx *refusalFixture, h uuid.UUID) (string, error) {
				res, err := fx.listing(h)
				return res.Status, err
			}},
		{"events listing 404", func(f *refusalGoogle, hold *refusalHold) { f.eventsStatus["cal-a"] = 404; f.hold = hold },
			func(fx *refusalFixture, h uuid.UUID) (string, error) {
				res, err := fx.listing(h)
				return res.Status, err
			}},
		{"events listing 403", func(f *refusalGoogle, hold *refusalHold) { f.eventsStatus["cal-a"] = 403; f.hold = hold },
			func(fx *refusalFixture, h uuid.UUID) (string, error) {
				res, err := fx.listing(h)
				return res.Status, err
			}},
		{"calendar list 401", func(f *refusalGoogle, hold *refusalHold) { f.calListStatus = 401; f.listHold = hold },
			func(fx *refusalFixture, _ uuid.UUID) (string, error) {
				res, err := fx.fam.ListMyCalendars(calendarCtx(fx.t), fx.user.ID)
				return res.Status, err
			}},
		{"calendar list 403", func(f *refusalGoogle, hold *refusalHold) { f.calListStatus = 403; f.listHold = hold },
			func(fx *refusalFixture, _ uuid.UUID) (string, error) {
				res, err := fx.fam.ListMyCalendars(calendarCtx(fx.t), fx.user.ID)
				return res.Status, err
			}},
		{"calendar list 404", func(f *refusalGoogle, hold *refusalHold) { f.calListStatus = 404; f.listHold = hold },
			func(fx *refusalFixture, _ uuid.UUID) (string, error) {
				res, err := fx.fam.ListMyCalendars(calendarCtx(fx.t), fx.user.ID)
				return res.Status, err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newRefusalFixture(t, "recnorefresh", false)
			h := fx.household("Reconnect", "cal-a")
			// Expired, so the call's token is fresh and a 401 is final.
			fx.connect("access", "refresh", true)
			before := fx.row()
			selBefore := fx.selectionRow(h)

			hold := &refusalHold{entered: make(chan struct{}), release: make(chan struct{})}
			var once sync.Once
			release := func() { once.Do(func() { close(hold.release) }) }
			t.Cleanup(release)
			fx.google.set(func(f *refusalGoogle) { tc.arm(f, hold) })
			type answer struct {
				status string
				err    error
			}
			done := make(chan answer, 1)
			go func() {
				status, err := tc.call(fx, h)
				done <- answer{status, err}
			}()
			select {
			case <-hold.entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the Calendar call never started")
			}

			// The real reconnect: the code exchange sends no refresh token, so
			// Connect keeps the stored one.
			fx.google.set(func(f *refusalGoogle) { f.noRefresh = true })
			if st, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err != nil || st.Status != app.CalendarConnected {
				t.Fatalf("Connect without a refresh token = %+v, %v, want connected", st, err)
			}
			replacement := fx.row()
			if got, _ := fx.cipher.Decrypt(replacement.RefreshTokenEnc); got != "refresh" {
				t.Fatalf("reconnected refresh token = %q, want the kept one", got)
			}
			if string(replacement.RefreshTokenEnc) == string(before.RefreshTokenEnc) {
				t.Fatal("a reconnect that kept the refresh token left its ciphertext unchanged, so a call on the old credential cannot be told from the new one")
			}
			selReconnected := fx.selectionRow(h)

			release()
			// The held call must have been answered with its refusal, after
			// the reconnect committed: it saw the refusal (status broken, as
			// before recording existed), and no error. A call that timed out
			// or was cut off answers with an error (the fake answers 504 when
			// its hold expires, and requireNoHoldExpired fails on it), so it
			// cannot pass for a refusal the stale-credential guard rejected.
			select {
			case got := <-done:
				if got.err != nil || got.status != app.CalendarBroken {
					t.Fatalf("held call answered %q, %v, want %q and no error: its refusal was not processed against the replaced credential", got.status, got.err, app.CalendarBroken)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the held call never returned")
			}
			fx.google.requireNoHoldExpired(t)
			if after := fx.row(); !reflect.DeepEqual(after, replacement) {
				t.Errorf("the old credential's refusal changed the reconnected row:\n before %+v\n after  %+v", replacement, after)
			}
			fx.requireClean("after the old credential's refusal")
			if got := fx.selectionRow(h); got != selReconnected || got != selBefore {
				t.Errorf("the old credential's refusal changed the selection row:\n before %s\n after  %s", selBefore, got)
			}
			// Not latched: another reconnect without a refresh token still works.
			if st, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err != nil || st.Status != app.CalendarConnected {
				t.Errorf("second Connect without a refresh token = %+v, %v, want connected", st, err)
			}
		})
	}
}

// A failing record write reaches the caller of the real entrypoint, and
// leaves the row as it was: a refresh Google rejects, a listing refused with
// 401 and a calendar-list 401.
func TestIntegration_CalendarRecordWriteFailureReachesCallers(t *testing.T) {
	t.Run("refresh rejected (invalid_grant)", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfailrefresh", false)
		h := fx.household("R", "cal-a")
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.refreshDenied = true })
		failRecordWrites(t, fx.pool, fx.user.ID)
		before, selBefore := fx.row(), fx.selectionRow(h)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing mark, want an error", res)
		}
		fx.requireRowsUnchanged("after a failed mark of a rejected refresh", h, before, selBefore)
		if _, err := fx.gc.Status(calendarCtx(t), fx.user.ID); err == nil {
			t.Error("Status with a failing mark returned no error")
		}
	})
	t.Run("listing 401", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfaillist401", true)
		h := fx.household("L", "cal-a")
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 401 })
		failRecordWrites(t, fx.pool, fx.user.ID)
		before, selBefore := fx.row(), fx.selectionRow(h)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing mark, want an error", res)
		}
		// The token the refresh minted was refused and not recorded: it must
		// not have been stored either (access ciphertext and expiry included).
		fx.requireRowsUnchanged("after a failed mark of a 401", h, before, selBefore)
	})
	t.Run("calendar list 401", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfaillist", false)
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.calListStatus = 401 })
		failRecordWrites(t, fx.pool, fx.user.ID)
		before := fx.row()
		_, err := fx.fam.ListMyCalendars(calendarCtx(t), fx.user.ID)
		if err == nil || errors.Is(err, app.ErrGoogleUnavailable) {
			t.Fatalf("ListMyCalendars error = %v, want the write failure", err)
		}
		fx.requireRowsUnchanged("after a failed mark of a calendar-list 401", uuid.Nil, before, "none")
	})
	t.Run("selection record after a refresh", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfailselrefresh", false)
		h := fx.household("S", "cal-a")
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 404 })
		failSelectionWrites(t, fx.pool, fx.user.ID)
		before, selBefore := fx.row(), fx.selectionRow(h)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing selection write, want an error", res)
		}
		fx.requireRowsUnchanged("after a failed selection record on a refreshed token", h, before, selBefore)
	})
	t.Run("selection clear after a refresh", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfailclrrefresh", false)
		h := fx.household("C", "cal-a")
		fx.seedRefusal(h, app.CauseCalendarNotFound)
		fx.connect("access", "refresh", true)
		fx.seedRefusal(h, app.CauseCalendarNotFound)
		failSelectionWrites(t, fx.pool, fx.user.ID)
		before, selBefore := fx.row(), fx.selectionRow(h)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing clear, want an error", res)
		}
		fx.requireRowsUnchanged("after a failed clear on a refreshed token", h, before, selBefore)
	})
	t.Run("a good call stores the refreshed token", func(t *testing.T) {
		fx := newRefusalFixture(t, "calgoodstores", false)
		h := fx.household("G", "cal-a")
		fx.connect("access", "refresh", true)
		before := fx.row()
		if res, err := fx.listing(h); err != nil || res.Status != app.FamilyCalendarOK {
			t.Fatalf("listing = %+v, %v, want ok", res, err)
		}
		after := fx.row()
		if string(after.AccessTokenEnc) == string(before.AccessTokenEnc) || !after.TokenExpiry.Time.After(time.Now()) {
			t.Errorf("a successful call did not store the refreshed token: expiry %v", after.TokenExpiry.Time)
		}
		if got, _ := fx.cipher.Decrypt(after.AccessTokenEnc); got != "minted" {
			t.Errorf("stored access token = %q, want the refreshed one", got)
		}
	})
}
