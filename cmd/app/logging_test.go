package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/softsrv/chorus/internal/http/middleware"
	"github.com/softsrv/chorus/internal/http/respond"
)

func TestProductionRequestLogging(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	setupLogger("production", &output)

	background := t.Context()
	slog.LogAttrs(background, slog.LevelDebug, "production filters debug")
	slog.LogAttrs(background, slog.LevelInfo, "startup", slog.String("env", "production"))
	logger := slog.Default().With(slog.String("component", "test"), slog.String("request_id", "not the owner")).
		WithGroup("operation").With(slog.Int("attempt", 2)).WithGroup("result")
	logger.LogAttrs(background, slog.LevelWarn, "worker", slog.Bool("ready", true))

	serve := middleware.RequestID(middleware.Logging(middleware.Recover(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/panic":
			panic("test panic")
		case "/failed-write":
			respond.JSON(r.Context(), w, http.StatusCreated, map[string]string{"value": "test"})
		case "/ok":
			slog.LogAttrs(r.Context(), slog.LevelInfo, "root event",
				slog.Group("", slog.String("request_id", "not the owner"), slog.Bool("retained", true)))
			logger.LogAttrs(r.Context(), slog.LevelInfo, "derived event", slog.Bool("ready", true))
			slog.Default().WithGroup("request_id").LogAttrs(r.Context(), slog.LevelInfo, "reserved group", slog.Bool("retained", true))
			respond.JSON(r.Context(), w, http.StatusOK, map[string]string{"value": "test"})
		}
	}))))

	expectLog(t, &output, "INFO", "startup", "", map[string]any{"env": "production"})
	grouped := map[string]any{"component": "test", "operation": map[string]any{
		"attempt": float64(2), "result": map[string]any{"ready": true},
	}}
	expectLog(t, &output, "WARN", "worker", "", grouped)
	if output.Len() != 0 {
		t.Fatalf("extra background records: %s", &output)
	}

	seen := map[string]bool{}
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/ok", http.StatusOK},
		{"/panic", http.StatusInternalServerError},
		{"/failed-write", http.StatusCreated},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := &logTestWriter{ResponseRecorder: httptest.NewRecorder(), fail: tc.path == "/failed-write"}
			serve.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
			id := w.Header().Get("X-Request-ID")
			if id == "" || seen[id] || w.Code != tc.status || w.headers != 1 || w.writes != 1 {
				t.Fatalf("ID=%q repeated=%v status=%d headers=%d writes=%d", id, seen[id], w.Code, w.headers, w.writes)
			}
			seen[id] = true
			switch tc.path {
			case "/ok":
				expectLog(t, &output, "INFO", "root event", id, map[string]any{"retained": true})
				expectLog(t, &output, "INFO", "derived event", id, grouped)
				expectLog(t, &output, "INFO", "reserved group", id, map[string]any{"retained": true})
			case "/panic":
				expectLog(t, &output, "ERROR", "panic in handler", id, map[string]any{"panic": "test panic"})
			case "/failed-write":
				expectLog(t, &output, "ERROR", "encode json response", id, map[string]any{"error": "test write failure"})
			}
			expectLog(t, &output, "INFO", "http request", id, map[string]any{
				"path": tc.path, "method": http.MethodGet, "status": float64(tc.status),
			})
			if output.Len() != 0 {
				t.Fatalf("extra request records: %s", &output)
			}
		})
	}
}

// Consume a single JSON log line, counting root IDs before decoding them into
// a map (where a duplicate key would otherwise overwrite its predecessor).
func expectLog(t *testing.T, output *bytes.Buffer, level, message, id string, fields map[string]any) {
	t.Helper()
	line, err := output.ReadBytes('\n')
	if err != nil {
		t.Fatalf("missing complete %q record: %v (%s)", message, err, line)
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		t.Fatalf("not a JSON record: %s", line)
	}
	ids := 0
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		if key == "request_id" {
			ids++
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			t.Fatal(err)
		}
	}
	wantIDs := 0
	if id != "" {
		wantIDs = 1
	}
	var record map[string]any
	if err := json.Unmarshal(line, &record); err != nil {
		t.Fatal(err)
	}
	if ids != wantIDs || (wantIDs == 1 && record["request_id"] != id) || record["level"] != level || record["msg"] != message {
		t.Fatalf("wanted %s %q and %d root request_id=%q: %s", level, message, wantIDs, id, line)
	}
	for key, want := range fields {
		if got := record[key]; !reflect.DeepEqual(got, want) {
			t.Fatalf("field %q = %#v, want %#v", key, got, want)
		}
	}
}

type logTestWriter struct {
	*httptest.ResponseRecorder
	fail            bool
	headers, writes int
}

func (w *logTestWriter) WriteHeader(status int) {
	w.headers++
	w.ResponseRecorder.WriteHeader(status)
}

func (w *logTestWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.fail {
		return 0, errors.New("test write failure")
	}
	return w.ResponseRecorder.Write(p)
}
