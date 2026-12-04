package auth_test

import (
	"testing"

	"github.com/softsrv/chorus/internal/auth"
)

func TestGenerateRefreshToken(t *testing.T) {
	t.Parallel()

	raw, hashed, err := auth.GenerateRefreshToken()
	if err != nil {
		t.Fatalf("GenerateRefreshToken: %v", err)
	}
	if raw == "" || hashed == "" {
		t.Fatal("expected non-empty raw and hashed tokens")
	}
	if raw == hashed {
		t.Fatal("raw and hashed must differ")
	}
}

func TestGenerateVerificationToken(t *testing.T) {
	t.Parallel()

	raw, hashed, err := auth.GenerateVerificationToken()
	if err != nil {
		t.Fatalf("GenerateVerificationToken: %v", err)
	}
	if raw == "" || hashed == "" {
		t.Fatal("expected non-empty raw and hashed tokens")
	}
	if raw == hashed {
		t.Fatal("raw and hashed must differ")
	}
	if auth.HashToken(raw) != hashed {
		t.Fatal("HashToken(raw) must equal the stored hash")
	}
	other, _, err := auth.GenerateVerificationToken()
	if err != nil {
		t.Fatalf("GenerateVerificationToken: %v", err)
	}
	if auth.HashToken(other) == hashed {
		t.Fatal("a different token must not match the stored hash")
	}
	if auth.HashToken(raw+"x") == hashed {
		t.Fatal("an altered token must not match the stored hash")
	}
	if auth.HashToken("") == hashed {
		t.Fatal("an empty token must not match the stored hash")
	}
}
