//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// calendarStandIn answers the Calendar API (calendarList, events, a single
// event and a PATCH of it) for one connected user and records every request
// with its bearer token.
type calendarStandIn struct {
	srv *httptest.Server

	mu       sync.Mutex
	requests []standInRequest
	access   string                      // the only access token accepted
	cals     map[string]string           // calendar id → summary
	events   map[string][]map[string]any // calendar id → items
}

type standInRequest struct {
	Method, Path, Auth string
}

func newCalendarStandIn(t *testing.T, access string) *calendarStandIn {
	t.Helper()
	f := &calendarStandIn{access: access, cals: map[string]string{}, events: map[string][]map[string]any{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		f.requests = append(f.requests, standInRequest{Method: r.Method, Path: r.URL.Path, Auth: auth})
		w.Header().Set("Content-Type", "application/json")
		if auth != f.access {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/calendarList":
			items := []map[string]any{}
			for id, name := range f.cals {
				items = append(items, map[string]any{"id": id, "summary": name})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/users/me/calendarList/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"accessRole": "owner"})
		case strings.HasPrefix(r.URL.Path, "/calendars/") && strings.Contains(r.URL.Path, "/events/"):
			id, eventID, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/calendars/"), "/events/")
			for _, it := range f.events[id] {
				if it["id"] != eventID {
					continue
				}
				if r.Method == http.MethodPatch {
					var patch map[string]any
					_ = json.NewDecoder(r.Body).Decode(&patch)
					for k, v := range patch {
						it[k] = v
					}
				}
				_ = json.NewEncoder(w).Encode(it)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/calendars/") && strings.HasSuffix(r.URL.Path, "/events"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/calendars/"), "/events")
			items := f.events[id]
			if items == nil {
				items = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "accessRole": "owner"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// patches counts the PATCH requests among reqs.
func patches(reqs []standInRequest) int {
	n := 0
	for _, r := range reqs {
		if r.Method == http.MethodPatch {
			n++
		}
	}
	return n
}

func (f *calendarStandIn) recorded() []standInRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]standInRequest(nil), f.requests...)
}

// connectCalendar stores a working Google connection for userID with the
// given access token, and returns a FamilyCalendar talking to the stand-in.
func connectCalendar(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, access, refresh string, f *calendarStandIn) *app.FamilyCalendar {
	t.Helper()
	q := db.New(pool)
	cipher, err := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewTokenCipher: %v", err)
	}
	ae, _ := cipher.Encrypt(access)
	re, _ := cipher.Encrypt(refresh)
	if _, err := q.UpsertGoogleCalendarConnection(context.Background(), db.UpsertGoogleCalendarConnectionParams{
		ID: uuid.Must(uuid.NewV7()), UserID: userID, AccessTokenEnc: ae, RefreshTokenEnc: re,
		TokenExpiry: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}, AccessLevel: "read_write",
	}); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	gc := app.NewGoogleCalendar(q, cipher, app.GoogleCalendarConfig{
		ClientID: "client-id", ClientSecret: "client-secret",
		TokenURL: f.srv.URL + "/token", RevokeURL: f.srv.URL + "/revoke", APIBaseURL: f.srv.URL,
	})
	return app.NewFamilyCalendar(q, gc)
}

// CLM-10: retiring QuestParty's own event editing deletes no data. Rows in the
// events table, inserted with raw SQL (no Go query writes to it any more), are
// unchanged after the full set of migrations (including 000007) and after the
// family calendar flows run for the same household.
func TestIntegration_FamilyCalendarKeepsEvents(t *testing.T) {
	pool := testDB(t)
	mailer := &captureMailer{}
	authSvc := testAuthService(t, pool, mailer)
	q := db.New(pool)
	households := app.NewHouseholdService(q, pool)
	ctx := context.Background()

	// The migration under test is applied: its table exists.
	var exists bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass('household_calendars') IS NOT NULL").Scan(&exists); err != nil || !exists {
		t.Fatalf("household_calendars missing (migration 000007 not applied?): %v", err)
	}

	alice := registerVerified(t, pool, authSvc, mailer, "keepevents").User.ID
	h, err := households.Create(ctx, alice, app.HouseholdInput{Name: "Keep", Timezone: "UTC"})
	if err != nil {
		t.Fatalf("Create household: %v", err)
	}
	start := time.Date(2026, 11, 5, 18, 0, 0, 0, time.UTC)
	var seeded []db.Event
	// Every column gets a distinctive value per row, including the nullable
	// created_by (NULL on the last row) and created_at/updated_at, which differ
	// from each other and from the insert time.
	for i, title := range []string{"Soccer", "Dentist", "Holiday"} {
		var ev db.Event
		var createdBy *uuid.UUID
		if i < 2 {
			createdBy = &alice
		}
		createdAt := time.Date(2025, 3, 1+i, 9, 30, 15, 123456000, time.UTC)
		updatedAt := createdAt.Add(time.Duration(i+1) * 72 * time.Hour)
		err := pool.QueryRow(ctx, `INSERT INTO events (id, household_id, title, description, location, starts_at, ends_at, all_day, created_by, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			RETURNING `+eventColumns,
			uuid.Must(uuid.NewV7()), h.ID, title,
			"Description of "+title+" with ünïcode, \"quotes\" and a\nnewline", "Location "+title+" #"+strconv.Itoa(i),
			start.Add(time.Duration(i)*24*time.Hour), start.Add(time.Duration(i)*24*time.Hour+time.Hour), i == 2, createdBy,
			createdAt, updatedAt,
		).Scan(scanEvent(&ev)...)
		if err != nil {
			t.Fatalf("insert event: %v", err)
		}
		seeded = append(seeded, ev)
	}

	// Re-apply this change's migration over the existing rows: down, then up.
	// Migration 000030 alters household_calendars, so it is taken down first
	// and brought back last, or the shared schema would lose its columns.
	for _, file := range []string{
		"000030_household_calendar_refusals.down.sql",
		"000007_family_calendar.down.sql", "000007_family_calendar.up.sql",
		"000030_household_calendar_refusals.up.sql",
	} {
		sql, err := os.ReadFile(filepath.Join("..", "..", "db", "migrations", file))
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
	assertEventsUnchanged(t, pool, h.ID, seeded, start)

	f := newCalendarStandIn(t, "access-keep")
	f.cals["fam@group.calendar.google.com"] = "Family"
	family := connectCalendar(t, pool, alice, "access-keep", "refresh-keep", f)
	if _, err := family.Set(ctx, alice, h.ID, "fam@group.calendar.google.com"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if res, err := family.ListEntries(ctx, alice, h.ID, start.Add(-24*time.Hour), start.Add(30*24*time.Hour)); err != nil || res.Status != app.FamilyCalendarOK {
		t.Fatalf("ListEntries: %+v %v", res, err)
	}
	if err := family.Clear(ctx, alice, h.ID); err != nil {
		t.Fatalf("Clear: %v", err)
	}

	assertEventsUnchanged(t, pool, h.ID, seeded, start)
}

const eventColumns = `id, household_id, title, description, location, starts_at, ends_at, all_day, created_by, created_at, updated_at`

func scanEvent(e *db.Event) []any {
	return []any{&e.ID, &e.HouseholdID, &e.Title, &e.Description, &e.Location, &e.StartsAt, &e.EndsAt,
		&e.AllDay, &e.CreatedBy, &e.CreatedAt, &e.UpdatedAt}
}

// assertEventsUnchanged reads the household's events with raw SQL, in the
// overlap range the test seeded, and compares them with the rows as inserted.
func assertEventsUnchanged(t *testing.T, pool *pgxpool.Pool, householdID uuid.UUID, seeded []db.Event, start time.Time) {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `SELECT `+eventColumns+` FROM events
		WHERE household_id = $1 AND starts_at < $2 AND ends_at >= $3
		ORDER BY starts_at ASC, id ASC LIMIT 100`,
		householdID, start.Add(30*24*time.Hour), start.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("select events: %v", err)
	}
	defer rows.Close()
	var got []db.Event
	for rows.Next() {
		var e db.Event
		if err := rows.Scan(scanEvent(&e)...); err != nil {
			t.Fatalf("scan event: %v", err)
		}
		got = append(got, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read events: %v", err)
	}
	if len(got) != len(seeded) {
		t.Fatalf("events rows = %d, want %d", len(got), len(seeded))
	}
	for i := range seeded {
		if !eventsEqual(seeded[i], got[i]) {
			t.Errorf("event %d changed: got %+v, want %+v", i, got[i], seeded[i])
		}
	}
}

// eventsEqual compares every column of two event rows: timestamps by instant
// and validity, and the nullable created_by by value.
func eventsEqual(w, g db.Event) bool {
	sameTime := func(a, b pgtype.Timestamptz) bool {
		return a.Valid == b.Valid && a.Time.Equal(b.Time)
	}
	sameUser := (w.CreatedBy == nil && g.CreatedBy == nil) ||
		(w.CreatedBy != nil && g.CreatedBy != nil && *w.CreatedBy == *g.CreatedBy)
	return g.ID == w.ID && g.HouseholdID == w.HouseholdID && g.Title == w.Title &&
		g.Description == w.Description && g.Location == w.Location && g.AllDay == w.AllDay &&
		sameUser &&
		sameTime(g.StartsAt, w.StartsAt) && sameTime(g.EndsAt, w.EndsAt) &&
		sameTime(g.CreatedAt, w.CreatedAt) && sameTime(g.UpdatedAt, w.UpdatedAt)
}
