//go:build integration

package http_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/softsrv/chorus/internal/db"
)

func TestGoogleCalendar_StaleRefreshFailure(t *testing.T) {
	for _, action := range []string{"reconnect", "disconnect"} {
		t.Run(action, func(t *testing.T) {
			pause := &calendarRefreshPause{entered: make(chan struct{}), release: make(chan struct{})}
			fake := newFakeCalendarGoogleWithPause(t, pause)
			s := newCalendarTestServer(t, fake)
			release := sync.OnceFunc(func() { close(pause.release) })
			t.Cleanup(release)
			fake.set(func(f *fakeCalendarGoogle) {
				f.refreshStatus, f.refreshError = http.StatusBadRequest, "invalid_grant"
				f.customAccess, f.refreshToken = "replacement-access", "replacement-refresh"
			})
			u := s.signUp("calstalerefresh")
			s.seedConnection(u.User.ID, "old-access", "old-refresh", "read_only", time.Now().Add(-time.Hour), false)
			old := s.connection(u.User.ID)

			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "GET", s.srv.URL+"/api/v1/me/google-calendar", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+u.AccessToken)
			type outcome struct {
				status int
				body   string
				err    error
			}
			result := make(chan outcome, 1)
			go func() {
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					result <- outcome{err: err}
					return
				}
				body, err := io.ReadAll(resp.Body)
				result <- outcome{resp.StatusCode, string(body), errors.Join(err, resp.Body.Close())}
			}()
			defer release()
			select {
			case <-pause.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("old refresh did not reach Google")
			}

			want := map[string]any{"status": "not_connected"}
			var replacement db.GoogleCalendarConnection
			if action == "reconnect" {
				if st := s.connectFlow(u.AccessToken); st != (calendarStatus{Status: "connected", Access: "read_write"}) {
					t.Fatalf("replacement status = %+v, want connected read_write", st)
				}
				replacement = s.connection(u.User.ID)
				if replacement.ID != old.ID {
					t.Fatal("reconnect must retain the row ID to exercise the ciphertext guards")
				}
				assertCalendarReplacement(t, s, replacement)
				want = map[string]any{"status": "connected", "access": "read_write"}
			} else {
				var st calendarStatus
				s.expect(http.StatusOK, "DELETE", "/api/v1/me/google-calendar", u.AccessToken, nil, &st)
				if st.Status != "not_connected" || s.connectionCount(u.User.ID) != 0 {
					t.Fatal("disconnect did not remove the row")
				}
			}
			release()
			select {
			case got := <-result:
				if got.err != nil {
					t.Fatalf("old status request: %v", got.err)
				}
				if pause.timedOut.Load() || fake.refreshHits.Load() != 1 || fake.lastRefreshToken() != "old-refresh" {
					t.Fatal("the paused refresh must deliver exactly one invalid_grant for the old credentials")
				}
				assertCalendarResponse(t, got.status, got.body, want)
			case <-ctx.Done():
				t.Fatal("old status request did not finish")
			}
			if action == "reconnect" {
				if !reflect.DeepEqual(s.connection(u.User.ID), replacement) {
					t.Error("old refresh changed the replacement row")
				}
			} else if s.connectionCount(u.User.ID) != 0 {
				t.Error("old refresh restored a disconnected row")
			}
		})
	}
}
