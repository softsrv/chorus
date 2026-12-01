package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/softsrv/chorus/internal/http/middleware"
)

func TestRecover(t *testing.T) {
	t.Parallel()

	h := middleware.Recover(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), `"message":"Something went wrong."`) {
		t.Errorf("expected a generic message, got %s", rr.Body.String())
	}
	if got := errorCode(t, rr); got != "internal_error" {
		t.Errorf("error code: got %q, want internal_error", got)
	}
}

func TestRecoverAbort(t *testing.T) {
	t.Parallel()

	h := middleware.Recover(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	rr := httptest.NewRecorder()
	rr.Code = 0 // Observe even an explicit WriteHeader(200) or implicit 200 from Write.
	recovered := func() (got any) {
		defer func() { got = recover() }()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
		return nil
	}()
	if recovered != http.ErrAbortHandler {
		t.Errorf("recovered %v, want the exact http.ErrAbortHandler sentinel", recovered)
	}
	if rr.Code != 0 || len(rr.Header()) != 0 || rr.Body.Len() != 0 {
		t.Errorf("abort wrote a response: status = %d, headers = %v, body = %q", rr.Code, rr.Header(), rr.Body.String())
	}
}
