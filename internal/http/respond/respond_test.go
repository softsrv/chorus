package respond

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

type writtenBody struct {
	OK bool `json:"ok"`
}

// JSON records the exact dynamic type of each success body it writes into
// the request's Trace (a *T stays *T, even a nil one); an error status (400 and above) records nothing, and without a
// Trace nothing is recorded and the body is still written.
func TestJSONRecordsWrittenType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		v      any
		want   []reflect.Type
	}{
		{"200 body", http.StatusOK, writtenBody{OK: true}, []reflect.Type{reflect.TypeFor[writtenBody]()}},
		{"201 pointer body keeps the pointer", http.StatusCreated, &writtenBody{}, []reflect.Type{reflect.TypeFor[*writtenBody]()}},
		{"typed nil pointer keeps the pointer", http.StatusOK, (*writtenBody)(nil), []reflect.Type{reflect.TypeFor[*writtenBody]()}},
		{"untyped nil", http.StatusOK, nil, []reflect.Type{nil}},
		{"399 is still success", 399, writtenBody{}, []reflect.Type{reflect.TypeFor[writtenBody]()}},
		{"400 error envelope", http.StatusBadRequest, ErrorBody{}, nil},
		{"500 error envelope", http.StatusInternalServerError, ErrorBody{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trace := &Trace{}
			rec := httptest.NewRecorder()
			JSON(WithTrace(context.Background(), trace), rec, tc.status, tc.v)
			if got := trace.Wrote(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("wrote types %v, want %v", got, tc.want)
			}
			if rec.Code != tc.status {
				t.Errorf("status %d, want %d", rec.Code, tc.status)
			}
		})
	}
	t.Run("Error records nothing", func(t *testing.T) {
		t.Parallel()
		trace := &Trace{}
		Error(WithTrace(context.Background(), trace), httptest.NewRecorder(), http.StatusNotFound, "not_found", "x")
		if got := trace.Wrote(); len(got) != 0 {
			t.Fatalf("wrote types %v, want none", got)
		}
	})
	t.Run("no trace records nothing and still writes", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		JSON(context.Background(), rec, http.StatusOK, writtenBody{OK: true})
		if rec.Body.String() != "{\"ok\":true}\n" {
			t.Fatalf("body %q", rec.Body.String())
		}
	})
}
