package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/http/respond"
)

// googleSignInServicer is the subset of app.GoogleSignIn the handler needs.
type googleSignInServicer interface {
	SignIn(ctx context.Context, idToken, timezone string, meta app.DeviceMeta) (app.TokenResult, error)
	WebClientID() string
}

// GoogleHandler serves the public auth config and Google sign-in.
// A nil service means Google sign-in is not configured.
type GoogleHandler struct {
	svc               googleSignInServicer
	calendarEnabled   bool
	passwordMinLength int
	meta              *AuthHandler // reuses deviceMeta so sessions are labelled like Login's
}

// NewGoogleHandler constructs a GoogleHandler. svc may be nil (disabled);
// calendarEnabled reports whether the Google Calendar service is configured.
func NewGoogleHandler(svc *app.GoogleSignIn, calendarEnabled bool, trustedProxyCount, passwordMinLength int) *GoogleHandler {
	h := &GoogleHandler{
		calendarEnabled:   calendarEnabled,
		passwordMinLength: passwordMinLength,
		meta:              &AuthHandler{trustedProxyCount: trustedProxyCount},
	}
	if svc != nil {
		h.svc = svc
	}
	return h
}

// Enabled reports whether Google sign-in is configured.
func (h *GoogleHandler) Enabled() bool { return h.svc != nil }

// authConfigJSON is the public GET /auth/config body. It carries only the web
// client ID, never the secret or the iOS and Android client IDs.
type authConfigJSON struct {
	GoogleSignIn      bool   `json:"google_sign_in"`
	GoogleCalendar    bool   `json:"google_calendar"`
	GoogleClientID    string `json:"google_client_id"`
	PasswordMinLength int    `json:"password_min_length"`
}

// googleSignInRequest is the POST /auth/google body.
type googleSignInRequest struct {
	IDToken    string `json:"id_token" contract:"required"`
	DeviceName string `json:"device_name"`
	Timezone   string `json:"timezone"`
}

// AuthConfig publishes the optional sign-in features, Google's web client ID,
// and the minimum new password length in bytes. It is available before sign-in.
func (h *GoogleHandler) AuthConfig(w http.ResponseWriter, r *http.Request) {
	body := authConfigJSON{
		GoogleSignIn:      h.Enabled(),
		GoogleCalendar:    h.Enabled() && h.calendarEnabled,
		PasswordMinLength: h.passwordMinLength,
	}
	if h.Enabled() {
		body.GoogleClientID = h.svc.WebClientID()
	}
	respond.JSON(r.Context(), w, http.StatusOK, body)
}

// GoogleSignIn exchanges a Google ID token from any configured app (web, iOS,
// Android) for the same token JSON as login. Every refusal of the token or
// the identity gets one generic error; the cause is only logged.
func (h *GoogleHandler) GoogleSignIn(w http.ResponseWriter, r *http.Request) {
	if !h.Enabled() {
		notFound(w, r)
		return
	}
	var req googleSignInRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	idToken := strings.TrimSpace(req.IDToken)
	if idToken == "" {
		respond.ValidationError(r.Context(), w, map[string]string{"id_token": "is required"})
		return
	}
	result, err := h.svc.SignIn(r.Context(), idToken, req.Timezone, h.meta.deviceMeta(r, req.DeviceName))
	if err != nil {
		if errors.Is(err, app.ErrGoogleSignInFailed) {
			respond.Error(r.Context(), w, http.StatusUnauthorized, "google_sign_in_failed", "Google sign-in could not be completed. Try again.")
			return
		}
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toTokens(result))
}

func notFound(w http.ResponseWriter, r *http.Request) {
	respond.Error(r.Context(), w, http.StatusNotFound, "not_found", "No such endpoint.")
}
