package app

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/bcrypt"
)

type heldEmail struct {
	entered chan struct{}
	release chan struct{}
}

type heldMailer map[string]heldEmail

func (m heldMailer) Send(to, _, _, _ string) error {
	mail := m[to]
	close(mail.entered)
	<-mail.release
	return nil
}

// startHeldEmail must run inside the bubble. It returns a release function
// that is safe to defer even if the test releases the worker explicitly.
func startHeldEmail(t *testing.T, svc *AuthService, mailer heldMailer, to string) func() {
	t.Helper()
	mail := heldEmail{entered: make(chan struct{}), release: make(chan struct{})}
	// Each caller waits for entered before adding another entry, so the
	// preceding Send has already completed its map lookup.
	mailer[to] = mail
	svc.goSend(func() {
		if err := svc.mailer.Send(to, "", "", ""); err != nil {
			t.Errorf("send held email: %v", err)
		}
	})
	<-mail.entered
	return func() {
		select {
		case <-mail.release:
		default:
			close(mail.release)
		}
	}
}

func requirePendingDrain(t *testing.T, done <-chan error) {
	t.Helper()
	synctest.Wait()
	select {
	case err := <-done:
		t.Fatalf("Shutdown returned while email was blocked: %v", err)
	default:
	}
}

func TestAuthShutdownDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mailer := make(heldMailer)
		svc := NewAuthService(nil, nil, mailer, AuthServiceConfig{BCryptCost: bcrypt.MinCost})
		release := startHeldEmail(t, svc, mailer, "first")
		defer release()

		const budget = 50 * time.Millisecond
		ctx, cancel := context.WithTimeout(t.Context(), budget)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- svc.Shutdown(ctx) }()

		time.Sleep(budget - time.Nanosecond)
		requirePendingDrain(t, done)
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Shutdown at deadline: got %v, want DeadlineExceeded", err)
			}
		default:
			t.Fatal("Shutdown did not return at the deadline while email was blocked")
		}
	})
}
