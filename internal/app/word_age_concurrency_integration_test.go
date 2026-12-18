//go:build integration

package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// Two grown-ups clear the birthday and the word age of the same kid on Word
// of the Day from two sessions at once (1.8). Both writers are held on the
// member's row lock behind a blocker until both wait, then released together:
// exactly one clear commits, the other is refused on its own field, and the
// kid still has a birthday or a word age and a word. Without the shared
// member lock in SetBirthday and SetWordAge, neither waits on the blocker and
// the test fails before it is released.
func TestIntegration_WordOfTheDay_ConcurrentClearsKeepOneAge(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-concurrent-clears")
	sam := f.member(f.h, "Sam", 8)
	if _, err := f.setWordOfTheDay(app.WordOfTheDayInput{Enabled: true, MemberIDs: []uuid.UUID{sam}, Points: num(1)}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if _, err := f.family.SetWordAge(f.ctx, f.admin, f.h, sam, i32(11), ""); err != nil {
		t.Fatalf("set word age: %v", err)
	}

	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	poller, err := pgx.ConnectConfig(ctx, f.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect lock poller: %v", err)
	}
	defer func() { _ = poller.Close(context.Background()) }()
	blocker, err := f.pool.Begin(ctx)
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
	if _, err := f.q.WithTx(blocker).LockFamilyMember(ctx, db.LockFamilyMemberParams{HouseholdID: f.h, ID: sam}); err != nil {
		t.Fatalf("lock member in blocker: %v", err)
	}

	type result struct {
		field string
		err   error
	}
	results := make(chan result, 2)
	go func() {
		_, err := f.family.SetBirthday(ctx, f.admin, f.h, sam, nil, "")
		results <- result{"birthday", err}
	}()
	go func() {
		_, err := f.family.SetWordAge(ctx, f.admin, f.h, sam, nil, "")
		results <- result{"word_age", err}
	}()

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		if err := poller.QueryRow(ctx, `WITH RECURSIVE waiting(pid) AS (
			SELECT $1::int
			UNION
			SELECT a.pid FROM pg_stat_activity a JOIN waiting w
			  ON w.pid = ANY(pg_blocking_pids(a.pid))
			WHERE a.wait_event_type = 'Lock' AND a.query LIKE '%FROM family_members%FOR UPDATE%'
		) SELECT count(*) - 1 FROM waiting`, blockerPID).Scan(&waiting); err != nil {
			t.Fatalf("observe both clears waiting on the member lock: %v", err)
		}
		if waiting == 2 {
			break
		}
		select {
		case early := <-results:
			t.Fatalf("clear of %s returned before the member lock was released (err %v): the writers are not serialized on the member", early.field, early.err)
		case <-ctx.Done():
			t.Fatalf("only %d clears waiting on the member lock: %v", waiting, ctx.Err())
		case <-ticker.C:
		}
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatalf("release member lock: %v", err)
	}

	won := 0
	for range 2 {
		select {
		case r := <-results:
			if r.err == nil {
				won++
				continue
			}
			validationField(t, r.err, r.field)
		case <-ctx.Done():
			t.Fatalf("waiting for the clears: %v", ctx.Err())
		}
	}
	if won != 1 {
		t.Fatalf("%d clears committed, want exactly one", won)
	}
	if b, w := f.birthdayOf(sam), f.wordAgeOf(sam); b.Birthday == nil && !w.Valid {
		t.Fatal("both the birthday and the word age are cleared on a kid with Word of the Day")
	}
	if q := f.wordQuests()[sam]; q.Word == nil {
		t.Fatal("the kid's Word of the Day quest has no word after the clears")
	}
}

// A valid word-age edit that fails inside its transaction on the PostgreSQL
// side surfaces an error to the caller and leaves the stored word age and
// birthday as they were.
func TestIntegration_SetWordAge_DatabaseFailureSurfacesAndKeepsState(t *testing.T) {
	f := newAgeRangeFixture(t, "wotd-age-fault")
	name := "Fault" + uuid.NewString()[:8]
	sam := f.member(f.h, name, 7)
	if _, err := f.family.SetWordAge(f.ctx, f.admin, f.h, sam, i32(10), ""); err != nil {
		t.Fatalf("set word age: %v", err)
	}
	before := f.birthdayOf(sam)

	// The trigger fails only this member's word-age updates.
	if _, err := f.pool.Exec(f.ctx, `CREATE OR REPLACE FUNCTION test_fail_word_age() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.name = '`+name+`' AND NEW.word_age IS DISTINCT FROM OLD.word_age THEN
				RAISE EXCEPTION 'word age update failed';
			END IF;
			RETURN NEW;
		END $$`); err != nil {
		t.Fatalf("create trigger function: %v", err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS test_fail_word_age() CASCADE`); err != nil {
			t.Errorf("drop fault trigger: %v", err)
		}
	})
	if _, err := f.pool.Exec(f.ctx, `CREATE TRIGGER test_fail_word_age BEFORE UPDATE ON family_members
		FOR EACH ROW EXECUTE FUNCTION test_fail_word_age()`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	for _, age := range []*int32{i32(14), nil} {
		_, err := f.family.SetWordAge(f.ctx, f.admin, f.h, sam, age, "")
		if err == nil {
			t.Fatalf("SetWordAge(%v) succeeded despite the failing update", age)
		}
		var vErr *app.ValidationError
		if errors.As(err, &vErr) || errors.Is(err, app.ErrNotFound) {
			t.Fatalf("SetWordAge(%v) = %v, want the database failure, not a refusal", age, err)
		}
		if w := f.wordAgeOf(sam); !w.Valid || w.Int32 != 10 {
			t.Fatalf("after the failed write the word age is %+v, want 10 kept", w)
		}
		after := f.birthdayOf(sam)
		if after.Birthday == nil || before.Birthday == nil || *after.Birthday != *before.Birthday {
			t.Fatalf("after the failed write the birthday is %v, want %v", after.Birthday, before.Birthday)
		}
	}
}
