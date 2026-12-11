package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/http/middleware"
	"github.com/softsrv/chorus/internal/http/respond"
)

func TestDecodeJSON(t *testing.T) {
	t.Parallel()

	type payload struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}

	cases := []struct {
		name        string
		contentType string
		body        string
		wantOK      bool
		wantStatus  int
	}{
		{"valid", "application/json", `{"name":"a","count":1}`, true, 0},
		{"charset param allowed", "application/json; charset=utf-8", `{"name":"a"}`, true, 0},
		{"wrong content type", "text/plain", `{"name":"a"}`, false, http.StatusUnsupportedMediaType},
		{"missing content type", "", `{"name":"a"}`, false, http.StatusUnsupportedMediaType},
		{"unknown field", "application/json", `{"name":"a","admin":true}`, false, http.StatusBadRequest},
		{"trailing data", "application/json", `{"name":"a"}{"name":"b"}`, false, http.StatusBadRequest},
		{"malformed", "application/json", `{"name":`, false, http.StatusBadRequest},
		{"empty body", "application/json", ``, false, http.StatusBadRequest},
		{"wrong type", "application/json", `{"count":"seven"}`, false, http.StatusUnprocessableEntity},
		{"too large", "application/json", `{"name":"` + strings.Repeat("x", 2048) + `"}`, false, http.StatusRequestEntityTooLarge},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			rr := httptest.NewRecorder()
			var ok bool
			middleware.BodyLimit(1024)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var p payload
				ok = decodeJSON(w, r, &p)
			})).ServeHTTP(rr, req)

			if ok != tc.wantOK {
				t.Fatalf("ok: got %v, want %v (status %d, body %s)", ok, tc.wantOK, rr.Code, rr.Body)
			}
			if !tc.wantOK && rr.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d (body %s)", rr.Code, tc.wantStatus, rr.Body)
			}
		})
	}
}

func TestWriteError_PIN(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"wrong pin", app.ErrWrongPIN, http.StatusForbidden, "wrong_pin"},
		{"admin pin required", app.ErrAdminPinRequired, http.StatusForbidden, "admin_pin_required"},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/test", nil)
			rr := httptest.NewRecorder()

			writeError(rr, req, tc.err)

			if rr.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d", rr.Code, tc.wantStatus)
			}
			if rr.Code == http.StatusUnauthorized {
				t.Errorf("status must never be 401 Unauthorized for PIN errors")
			}

			var body respond.ErrorBody
			if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
				t.Fatalf("decode error body: %v", err)
			}
			if body.Error.Code != tc.wantCode {
				t.Errorf("code: got %q, want %q", body.Error.Code, tc.wantCode)
			}
		})
	}
}

// TestWriteError_AgeRestricted pins the answer to an accept or share for a
// member outside the quest's age range: 409 age_restricted with its message.
func TestWriteError_AgeRestricted(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "/test", nil)
	rr := httptest.NewRecorder()

	writeError(rr, req, fmt.Errorf("accept: %w", app.ErrAgeRestricted))

	if rr.Code != http.StatusConflict {
		t.Errorf("status: got %d, want %d", rr.Code, http.StatusConflict)
	}
	var body respond.ErrorBody
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body.Error.Code != "age_restricted" {
		t.Errorf("code: got %q, want age_restricted", body.Error.Code)
	}
	if body.Error.Message != "This quest is outside that member's age range." {
		t.Errorf("message: got %q", body.Error.Message)
	}
}

// parseJSON records the type it decodes into when the request carries a
// Trace (even when the body is then refused), and nothing without one.
func TestParseJSONRecordsDecodedType(t *testing.T) {
	t.Parallel()
	type payload struct {
		Name string `json:"name"`
	}
	for _, tc := range []struct{ name, contentType, body string }{
		{"decoded", "application/json", `{"name":"a"}`},
		{"refused body", "text/plain", `{"name":"a"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trace := &respond.Trace{}
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			req = req.WithContext(respond.WithTrace(req.Context(), trace))
			var p payload
			_ = parseJSON(req, &p)
			got := trace.Decoded()
			if len(got) != 1 || got[0] != reflect.TypeFor[payload]() {
				t.Fatalf("decoded types %v, want [payload]", got)
			}
			if len(trace.Wrote()) != 0 {
				t.Errorf("wrote types %v, want none", trace.Wrote())
			}
		})
	}
	t.Run("no trace records nothing", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"a"}`))
		req.Header.Set("Content-Type", "application/json")
		var p payload
		if fail := parseJSON(req, &p); fail != nil || p.Name != "a" {
			t.Fatalf("parseJSON without a trace: fail=%v name=%q", fail != nil, p.Name)
		}
	})
}
