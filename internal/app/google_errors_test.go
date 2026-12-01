package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// tagGoogleError: rate limits and Google outages are temporary
// (ErrGoogleUnavailable, 503 + Retry-After), a 401 is forbidden like the
// listing's broken, never a 502 rejection.
func TestTagGoogleError(t *testing.T) {
	notEditable := ErrEntryNotEditable
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"429", &googleAPIError{status: http.StatusTooManyRequests}, ErrGoogleUnavailable},
		{"500", &googleAPIError{status: http.StatusInternalServerError}, ErrGoogleUnavailable},
		{"502", &googleAPIError{status: http.StatusBadGateway}, ErrGoogleUnavailable},
		{"503", &googleAPIError{status: http.StatusServiceUnavailable}, ErrGoogleUnavailable},
		{"403 rate limit", &googleAPIError{status: http.StatusForbidden, rateLimited: true}, ErrGoogleUnavailable},
		{"401", &googleAPIError{status: http.StatusUnauthorized}, ErrForbidden},
		{"403", &googleAPIError{status: http.StatusForbidden}, notEditable},
		{"404", &googleAPIError{status: http.StatusNotFound}, ErrEntryGone},
		{"410", &googleAPIError{status: http.StatusGone}, ErrEntryGone},
		{"400", &googleAPIError{status: http.StatusBadRequest}, ErrGoogleRejected},
		{"409", &googleAPIError{status: http.StatusConflict}, ErrGoogleRejected},
		{"transport", errGoogleUnavailable, ErrGoogleUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tagGoogleError(tc.err, notEditable); !errors.Is(got, tc.want) {
				t.Errorf("tagGoogleError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// The listing reports broken only for a refusal the setter must fix; a
// rate-limit 403, a 429 or a 5xx is transient instead.
func TestRefusedVersusTransient(t *testing.T) {
	for _, tc := range []struct {
		name               string
		err                error
		refused, transient bool
	}{
		{"401", &googleAPIError{status: 401}, true, false},
		{"403", &googleAPIError{status: 403}, true, false},
		{"404", &googleAPIError{status: 404}, true, false},
		{"403 rateLimitExceeded", &googleAPIError{status: 403, rateLimited: true}, false, true},
		{"429", &googleAPIError{status: 429}, false, true},
		{"500", &googleAPIError{status: 500}, false, true},
		{"503", &googleAPIError{status: 503}, false, true},
		{"400", &googleAPIError{status: 400}, false, false},
		{"other error", errors.New("x"), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := refusedByGoogle(tc.err); got != tc.refused {
				t.Errorf("refusedByGoogle = %v, want %v", got, tc.refused)
			}
			if got := transientByGoogle(tc.err); got != tc.transient {
				t.Errorf("transientByGoogle = %v, want %v", got, tc.transient)
			}
		})
	}
}

// apiDo reads a 403's reason: rateLimitExceeded, userRateLimitExceeded,
// dailyLimitExceeded and quotaExceeded are temporary; any other 403
// (forbidden, insufficientPermissions) is a refusal.
func TestAPIDoRateLimitReason(t *testing.T) {
	for _, tc := range []struct {
		name, body  string
		rateLimited bool
	}{
		{"rateLimitExceeded", `{"error":{"code":403,"errors":[{"domain":"usageLimits","reason":"rateLimitExceeded"}]}}`, true},
		{"userRateLimitExceeded", `{"error":{"code":403,"errors":[{"domain":"usageLimits","reason":"userRateLimitExceeded"}]}}`, true},
		{"dailyLimitExceeded", `{"error":{"code":403,"errors":[{"domain":"usageLimits","reason":"dailyLimitExceeded"}]}}`, true},
		{"quotaExceeded", `{"error":{"code":403,"errors":[{"domain":"usageLimits","reason":"quotaExceeded"}]}}`, true},
		{"forbidden", `{"error":{"code":403,"errors":[{"domain":"global","reason":"forbidden"}]}}`, false},
		{"insufficientPermissions", `{"error":{"code":403,"errors":[{"domain":"global","reason":"insufficientPermissions"}]}}`, false},
		{"not json", `nope`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			g := NewGoogleCalendar(nil, nil, GoogleCalendarConfig{APIBaseURL: srv.URL})
			var out struct{}
			err := g.apiGet(t.Context(), "tok", "/x", nil, &out)
			var apiErr *googleAPIError
			if !errors.As(err, &apiErr) || apiErr.status != 403 || apiErr.rateLimited != tc.rateLimited {
				t.Fatalf("err = %#v, want 403 rateLimited=%v", err, tc.rateLimited)
			}
			if strings.Contains(err.Error(), "usageLimits") || strings.Contains(err.Error(), "nope") {
				t.Errorf("error %q carries Google's body", err)
			}
			if refusedByGoogle(err) == tc.rateLimited || transientByGoogle(err) != tc.rateLimited {
				t.Errorf("refused=%v transient=%v for rateLimited=%v", refusedByGoogle(err), transientByGoogle(err), tc.rateLimited)
			}
		})
	}
}

// refusalFor maps where a call was aimed and the answer's status to the fixed
// cause and actor to store, never Google's text: a rate limit, 429, 5xx, a
// network error or a status the scope says nothing about records nothing.
func TestRefusalFor(t *testing.T) {
	rate403 := &googleAPIError{status: 403, rateLimited: true}
	for _, tc := range []struct {
		name      string
		scope     refusalScope
		err       error
		wantOK    bool
		wantCause FailureCause
		wantActor FailureActor
	}{
		{"list 401", scopeCalendarList, &googleAPIError{status: 401}, true, CauseTokenUnauthorized, ActorConnectingMember},
		{"list 403", scopeCalendarList, &googleAPIError{status: 403}, true, CauseCalendarListRefused, ActorConnectingMember},
		{"list 404", scopeCalendarList, &googleAPIError{status: 404}, true, CauseCalendarListRefused, ActorConnectingMember},
		{"calendar 401", scopeCalendar, &googleAPIError{status: 401}, true, CauseTokenUnauthorized, ActorConnectingMember},
		{"calendar 403", scopeCalendar, &googleAPIError{status: 403}, true, CauseCalendarForbidden, ActorFamilyCalendarSetter},
		{"calendar 404", scopeCalendar, &googleAPIError{status: 404}, true, CauseCalendarNotFound, ActorFamilyCalendarSetter},
		{"entry 401", scopeEntry, &googleAPIError{status: 401}, true, CauseTokenUnauthorized, ActorConnectingMember},
		{"entry 403", scopeEntry, &googleAPIError{status: 403}, false, "", ""},
		{"entry 404", scopeEntry, &googleAPIError{status: 404}, false, "", ""},
		{"entry 410", scopeEntry, &googleAPIError{status: 410}, false, "", ""},
		{"list rate-limit 403", scopeCalendarList, rate403, false, "", ""},
		{"calendar rate-limit 403", scopeCalendar, rate403, false, "", ""},
		{"429", scopeCalendar, &googleAPIError{status: 429}, false, "", ""},
		{"500", scopeCalendarList, &googleAPIError{status: 500}, false, "", ""},
		{"503", scopeCalendar, &googleAPIError{status: 503}, false, "", ""},
		{"400", scopeCalendar, &googleAPIError{status: 400}, false, "", ""},
		{"409", scopeCalendarList, &googleAPIError{status: 409}, false, "", ""},
		{"network error", scopeCalendar, errGoogleUnavailable, false, "", ""},
		{"other error", scopeCalendarList, errors.New("x"), false, "", ""},
		{"nil", scopeCalendar, nil, false, "", ""},
		{"lookup 404 keeps the status", scopeCalendar, &calendarLookupError{err: &googleAPIError{status: 404}}, true, CauseCalendarNotFound, ActorFamilyCalendarSetter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause, actor, ok := refusalFor(tc.scope, tc.err)
			if ok != tc.wantOK || cause != tc.wantCause || actor != tc.wantActor {
				t.Errorf("refusalFor = %q, %q, %v; want %q, %q, %v", cause, actor, ok, tc.wantCause, tc.wantActor, tc.wantOK)
			}
		})
	}
}

// The access-role lookup's error is still Google's answer to the tag mapping.
func TestTagGoogleErrorThroughLookup(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{{404, ErrEntryGone}, {403, ErrForbidden}, {401, ErrForbidden}, {503, ErrGoogleUnavailable}} {
		err := &calendarLookupError{err: &googleAPIError{status: tc.status}}
		if got := tagGoogleError(err, ErrForbidden); !errors.Is(got, tc.want) {
			t.Errorf("lookup %d: tagGoogleError = %v, want %v", tc.status, got, tc.want)
		}
	}
}
