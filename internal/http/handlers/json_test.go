package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

func TestHistoryPage(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		query      string
		wantLimit  int32
		wantOffset int32
	}{
		{"defaults", "", 50, 0},
		{"in range", "?limit=7&offset=3", 7, 3},
		{"zero limit", "?limit=0", 1, 0},
		{"negative limit", "?limit=-5", 1, 0},
		{"limit above 100", "?limit=101", 100, 0},
		{"limit beyond int32", "?limit=4294967346", 100, 0},
		{"negative offset", "?offset=-1", 50, 0},
		{"negative offset beyond int32", "?offset=-4294967296", 50, 0},
		{"offset at MaxInt32", "?offset=2147483647", 50, math.MaxInt32},
		{"offset at 2^31", "?offset=2147483648", 50, math.MaxInt32},
		{"offset at 2^32", "?offset=4294967296", 50, math.MaxInt32},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
			limit, offset, err := historyPage(r)
			if err != nil {
				t.Fatalf("historyPage(%q): %v", tc.query, err)
			}
			if limit != tc.wantLimit || offset != tc.wantOffset {
				t.Errorf("historyPage(%q) = (%d, %d), want (%d, %d)", tc.query, limit, offset, tc.wantLimit, tc.wantOffset)
			}
		})
	}

	invalid := []struct {
		query string
		field string
	}{
		{"?limit=abc", "limit"},
		{"?offset=1.5", "offset"},
	}
	for _, tc := range invalid {
		t.Run("invalid "+tc.field, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
			_, _, err := historyPage(r)
			var validation *app.ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("historyPage(%q) error = %v, want *app.ValidationError", tc.query, err)
			}
			if len(validation.Fields) != 1 || validation.Fields[tc.field] == "" {
				t.Errorf("historyPage(%q) error fields = %v, want an error on %q only", tc.query, validation.Fields, tc.field)
			}
		})
	}
}

func TestNumberField(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  json.RawMessage
		want app.NumberField
	}{
		{"absent", nil, app.NumberField{}},
		{"null", json.RawMessage(`null`), app.NumberField{}},
		{"zero", json.RawMessage(`0`), app.NumberField{Set: true}},
		{"fraction", json.RawMessage(`1.5`), app.NumberField{Set: true, Invalid: true}},
		{"quoted number", json.RawMessage(`"5"`), app.NumberField{Set: true, Invalid: true}},
		{"above int32", json.RawMessage(`2147483648`), app.NumberField{Set: true, Value: 2147483648}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := numberField(tc.raw); got != tc.want {
				t.Errorf("numberField(%q) = %+v, want %+v", tc.raw, got, tc.want)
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

// parseJSON records the type it decoded a body into when the request carries
// a Trace, nothing for a body it rejected, and nothing without a Trace.
func TestParseJSONRecordsDecodedType(t *testing.T) {
	t.Parallel()
	type payload struct {
		Name string `json:"name"`
	}
	for _, tc := range []struct {
		name, contentType, body string
		wantRecorded            bool
	}{
		{"decoded", "application/json", `{"name":"a"}`, true},
		{"wrong content type", "text/plain", `{"name":"a"}`, false},
		{"unknown field", "application/json", `{"name":"a","x":1}`, false},
		{"malformed", "application/json", `{"name":`, false},
		{"trailing data", "application/json", `{"name":"a"}{"name":"b"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trace := &respond.Trace{}
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			req = req.WithContext(respond.WithTrace(req.Context(), trace))
			var p payload
			fail := parseJSON(req, &p)
			if (fail == nil) != tc.wantRecorded {
				t.Fatalf("parseJSON accepted = %v, want %v", fail == nil, tc.wantRecorded)
			}
			var want []reflect.Type
			if tc.wantRecorded {
				want = []reflect.Type{reflect.TypeFor[payload]()}
			}
			if got := trace.Decoded(); !reflect.DeepEqual(got, want) {
				t.Errorf("decoded types %v, want %v", got, want)
			}
			if len(trace.Wrote()) != 0 {
				t.Errorf("wrote types %v, want none", trace.Wrote())
			}
		})
	}
	t.Run("no trace", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"a"}`))
		req.Header.Set("Content-Type", "application/json")
		var p payload
		if fail := parseJSON(req, &p); fail != nil || p.Name != "a" {
			t.Fatalf("parseJSON without a trace: failed=%v name=%q", fail != nil, p.Name)
		}
	})
}

// TestWriteError_WordChanged pins the answer to a Word of the Day mark done
// whose word changed since the kid's page read it: 409 word_changed.
func TestWriteError_WordChanged(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "/test", nil)
	rr := httptest.NewRecorder()

	writeError(rr, req, fmt.Errorf("mark done: %w", app.ErrWordChanged))

	if rr.Code != http.StatusConflict {
		t.Errorf("status: got %d, want %d", rr.Code, http.StatusConflict)
	}
	var body respond.ErrorBody
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body.Error.Code != "word_changed" {
		t.Errorf("code: got %q, want word_changed", body.Error.Code)
	}
}
