package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/http/middleware"
	"github.com/softsrv/chorus/internal/http/respond"
)

// decodeJSON strictly decodes the request body into dst. It requires an
// application/json content type, rejects unknown fields and trailing data, and
// writes the appropriate error response itself. It returns false if the
// handler should stop.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if fail := parseJSON(r, dst); fail != nil {
		fail(w)
		return false
	}
	return true
}

// parseJSON is decodeJSON without the response: it returns nil when the body
// was decoded into dst, else the function that writes the error response. A
// handler that must authorize the caller before it reveals anything about the
// body holds the function until the gate has passed. A body decoded into dst
// is recorded in the request's respond.Trace, if it has one; a rejected body
// records nothing.
func parseJSON(r *http.Request, dst any) func(http.ResponseWriter) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return func(w http.ResponseWriter) {
			respond.Error(r.Context(), w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		}
	}

	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return func(w http.ResponseWriter) { writeDecodeError(r.Context(), w, err) }
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return func(w http.ResponseWriter) {
			respond.Error(r.Context(), w, http.StatusBadRequest, "invalid_json", "Request body must contain a single JSON object.")
		}
	}
	respond.TraceDecoded(r.Context(), dst)
	return nil
}

func writeDecodeError(ctx context.Context, w http.ResponseWriter, err error) {
	var (
		syntaxErr  *json.SyntaxError
		typeErr    *json.UnmarshalTypeError
		maxErr     *http.MaxBytesError
		timeErr    *time.ParseError
		invalidErr *json.InvalidUnmarshalError
	)
	switch {
	case errors.As(err, &maxErr):
		respond.Error(ctx, w, http.StatusRequestEntityTooLarge, "body_too_large", "Request body is too large.")
	case errors.As(err, &typeErr) && typeErr.Field != "":
		respond.ValidationError(ctx, w, map[string]string{typeErr.Field: "has the wrong type"})
	case errors.As(err, &timeErr):
		respond.Error(ctx, w, http.StatusBadRequest, "invalid_json", "Timestamps must be RFC 3339, e.g. 2026-01-02T15:04:05Z.")
	case errors.As(err, &invalidErr):
		// Programming error, not a client error.
		slog.LogAttrs(ctx, slog.LevelError, "decode json: invalid target", slog.Any("error", err))
		respond.Error(ctx, w, http.StatusInternalServerError, "internal_error", "Something went wrong.")
	case errors.As(err, &syntaxErr), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		respond.Error(ctx, w, http.StatusBadRequest, "invalid_json", "Request body is not valid JSON.")
	default:
		// Covers DisallowUnknownFields ("json: unknown field \"x\"") and other
		// decoder errors. The message names only the field, which the client sent.
		respond.Error(ctx, w, http.StatusBadRequest, "invalid_json", err.Error())
	}
}

// writeError maps a service-layer error to an HTTP response. Unexpected errors
// are logged and reported as a generic 500 so internals never leak to clients.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		vErr  *app.ValidationError
		ipErr *app.InsufficientPointsError
		rlErr app.RateLimitedError
	)
	switch {
	case errors.As(err, &ipErr):
		// The reason is the message, so a client shows it as is; fields
		// names points as for any 422 on points.
		respond.JSON(r.Context(), w, http.StatusUnprocessableEntity, respond.ErrorBody{Error: respond.ErrorDetail{
			Code: "insufficient_points", Message: ipErr.Error(), Fields: map[string]string{"points": ipErr.Error()},
		}})
	case errors.As(err, &vErr):
		respond.ValidationError(r.Context(), w, vErr.Fields)
	case errors.As(err, &rlErr):
		w.Header().Set("Retry-After", strconv.Itoa(int(time.Until(rlErr.RetryAt).Seconds())+1))
		respond.Error(r.Context(), w, http.StatusTooManyRequests, "rate_limited", "Too many requests. Try again later.")
	case errors.Is(err, app.ErrNotFound):
		respond.Error(r.Context(), w, http.StatusNotFound, "not_found", "Not found.")
	case errors.Is(err, app.ErrForbidden):
		respond.Error(r.Context(), w, http.StatusForbidden, "forbidden", "You don't have permission to do that.")
	case errors.Is(err, app.ErrInvalidCredentials):
		respond.Error(r.Context(), w, http.StatusUnauthorized, "invalid_credentials", "Invalid email or password.")
	case errors.Is(err, app.ErrAccountLocked):
		respond.Error(r.Context(), w, http.StatusLocked, "account_locked", "Account is temporarily locked. Try again later.")
	case errors.Is(err, app.ErrTokenNotFound), errors.Is(err, app.ErrTokenExpired),
		errors.Is(err, app.ErrTokenUsed), errors.Is(err, app.ErrTokenRevoked), errors.Is(err, app.ErrTokenInvalid):
		respond.Error(r.Context(), w, http.StatusBadRequest, "invalid_token", "This link or token is invalid or has expired.")
	case errors.Is(err, app.ErrEmailAlreadyVerified):
		respond.Error(r.Context(), w, http.StatusConflict, "already_verified", "Email is already verified.")
	case errors.Is(err, app.ErrGoogleUnavailable):
		w.Header().Set("Retry-After", "30")
		respond.Error(r.Context(), w, http.StatusServiceUnavailable, "google_unavailable", "Google Calendar is temporarily unavailable. Try again shortly.")
	case errors.Is(err, app.ErrGoogleCalendarFailed):
		respond.Error(r.Context(), w, http.StatusBadRequest, "google_calendar_failed", "Google Calendar connection failed. Try again.")
	case errors.Is(err, app.ErrEntryGone):
		respond.Error(r.Context(), w, http.StatusNotFound, "entry_gone", "This calendar entry no longer exists.")
	case errors.Is(err, app.ErrEntryNotEditable):
		respond.Error(r.Context(), w, http.StatusForbidden, "not_editable", "This calendar entry can't be edited.")
	case errors.Is(err, app.ErrGoogleRejected):
		respond.Error(r.Context(), w, http.StatusBadGateway, "google_rejected", "Google Calendar rejected the change.")
	case errors.Is(err, app.ErrWrongTargetPIN):
		// Same code as any wrong PIN; fields names the target's PIN so a
		// client can tell it from the acting member's.
		respond.JSON(r.Context(), w, http.StatusForbidden, respond.ErrorBody{Error: respond.ErrorDetail{
			Code: "wrong_pin", Message: "Wrong PIN.", Fields: map[string]string{"target_pin": "is wrong"},
		}})
	case errors.Is(err, app.ErrWrongPIN):
		respond.Error(r.Context(), w, http.StatusForbidden, "wrong_pin", "Wrong PIN.")
	case errors.Is(err, app.ErrAdminPinRequired):
		respond.Error(r.Context(), w, http.StatusForbidden, "admin_pin_required", "Admin PIN is required.")
	case errors.Is(err, app.ErrQuestTaken):
		respond.Error(r.Context(), w, http.StatusConflict, "quest_taken", "This quest has already been taken.")
	case errors.Is(err, app.ErrAlreadyParticipant):
		respond.Error(r.Context(), w, http.StatusConflict, "already_participant", "That member is already on this quest.")
	case errors.Is(err, app.ErrAgeRestricted):
		respond.Error(r.Context(), w, http.StatusConflict, "age_restricted", "This quest is outside that member's age range.")
	case errors.Is(err, app.ErrNotForMember):
		respond.Error(r.Context(), w, http.StatusConflict, "not_for_member", "This quest is just for another family member.")
	case errors.Is(err, app.ErrWordOfTheDayQuest):
		respond.Error(r.Context(), w, http.StatusConflict, "word_of_the_day_quest", "Word of the Day quests are changed in Educational tools.")
	default:
		slog.LogAttrs(r.Context(), slog.LevelError, "unhandled error",
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Any("error", err),
		)
		respond.Error(r.Context(), w, http.StatusInternalServerError, "internal_error", "Something went wrong.")
	}
}

// pathUUID parses a UUID path parameter. Malformed IDs get a 404, the same as
// a well-formed ID that doesn't exist.
func pathUUID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		respond.Error(r.Context(), w, http.StatusNotFound, "not_found", "Not found.")
		return uuid.UUID{}, false
	}
	return id, true
}

// queryInt parses an optional integer query parameter, falling back to def.
func queryInt(r *http.Request, name string, def int) (int, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, &app.ValidationError{Fields: map[string]string{name: "must be an integer"}}
	}
	return n, nil
}

// historyPage is the one paging rule of the history reads (points history,
// reward history): ?limit= defaults to defaultPageSize and is clamped to
// 1..100; ?offset= defaults to 0 and is clamped to 0..MaxInt32. Both are
// clamped as plain ints before the int32 conversion, so an oversized offset
// reads past the end (an empty page) instead of wrapping into another page.
// A non-integer is a ValidationError (422).
func historyPage(r *http.Request) (limit, offset int32, err error) {
	l, err := queryInt(r, "limit", defaultPageSize)
	if err != nil {
		return 0, 0, err
	}
	o, err := queryInt(r, "offset", 0)
	if err != nil {
		return 0, 0, err
	}
	l = min(max(l, 1), 100)
	o = min(max(o, 0), math.MaxInt32)
	return int32(l), int32(o), nil
}

// queryTime parses a required RFC 3339 query parameter.
func queryTime(r *http.Request, name string) (time.Time, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return time.Time{}, &app.ValidationError{Fields: map[string]string{name: "is required"}}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, &app.ValidationError{Fields: map[string]string{name: "must be an RFC 3339 timestamp"}}
	}
	return t, nil
}

// currentUser returns the authenticated user. Routes using it must be wrapped
// in middleware.Authenticate; reaching it without a user is a wiring bug.
func currentUser(r *http.Request) uuid.UUID {
	u, ok := middleware.UserFromContext(r.Context())
	if !ok {
		panic(fmt.Sprintf("handler for %s %s reached without authentication", r.Method, r.URL.Path)) //nolint:forbidigo // Missing auth middleware is a routing invariant, not a client validation error.
	}
	return u.ID
}
