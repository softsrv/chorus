package http_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/softsrv/chorus/internal/app"
	internalhttp "github.com/softsrv/chorus/internal/http"
)

func TestRouter_AuthConfigPasswordMinimum(t *testing.T) {
	// A value above bcrypt's ceiling makes it visible if the endpoint clamps
	// the advertised minimum length instead of reporting the service configuration.
	const minLength = 100
	auth := app.NewAuthService(nil, nil, nil, app.AuthServiceConfig{
		BCryptCost: bcrypt.MinCost, PasswordMinLen: minLength,
	})
	router := internalhttp.NewRouter(t.Context(), internalhttp.RouterConfig{AuthSvc: auth, Secure: true})
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/auth/config", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /auth/config: status %d, body %s", rr.Code, rr.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode auth config: %v", err)
	}
	want := map[string]any{
		"google_sign_in": false, "google_calendar": false, "google_client_id": "",
		"password_min_length": float64(minLength),
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("auth config = %v, want %v", body, want)
	}
}
