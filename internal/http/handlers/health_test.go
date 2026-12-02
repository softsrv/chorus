package handlers

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type healthPinger struct{ err error }

func (p healthPinger) Ping(context.Context) error { return p.err }

type failingHealthWriter struct {
	header            http.Header
	statuses          []int
	writes            int
	wroteBeforeStatus bool
	err               error
}

func (w *failingHealthWriter) Header() http.Header { return w.header }

func (w *failingHealthWriter) WriteHeader(status int) { w.statuses = append(w.statuses, status) }

func (w *failingHealthWriter) Write([]byte) (int, error) {
	w.writes++
	if len(w.statuses) == 0 {
		w.wroteBeforeStatus = true
	}
	return 0, w.err
}

func TestHealthWriteFailure(t *testing.T) {
	writeErr := errors.New("health writer failed")
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		status  int
	}{
		{"liveness", HandleLiveness, http.StatusOK},
		{"ready", HandleReadiness(healthPinger{}), http.StatusOK},
		{"unready", HandleReadiness(healthPinger{errors.New("database unavailable")}), http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			w := &failingHealthWriter{header: make(http.Header), err: writeErr}
			tc.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))

			if !slices.Equal(w.statuses, []int{tc.status}) || w.writes != 1 || w.wroteBeforeStatus {
				t.Errorf("status writes = %v, body writes = %d, body before status = %t; want one %d status followed by one write", w.statuses, w.writes, w.wroteBeforeStatus, tc.status)
			}
			got := logs.String()
			if strings.Count(got, "write health response failed") != 1 || !strings.Contains(got, writeErr.Error()) {
				t.Errorf("expected one diagnostic with the write failure, got %q", got)
			}
		})
	}
}
