package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"photo-vault/internal/store"
)

func TestPasswordHashAndVerifyArgon2id(t *testing.T) {
	hash, err := HashPassword("s3cr3t-pass!")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$") {
		t.Fatalf("expected argon2id PHC hash, got %q", hash)
	}
	ok, err := VerifyPassword("s3cr3t-pass!", hash)
	if err != nil || !ok {
		t.Fatalf("expected password verification success, ok=%v err=%v", ok, err)
	}
	ok, err = VerifyPassword("wrong", hash)
	if err != nil || ok {
		t.Fatalf("expected wrong password rejection, ok=%v err=%v", ok, err)
	}
}

func TestVerifyPasswordBcrypt(t *testing.T) {
	hashBytes, err := bcrypt.GenerateFromPassword([]byte("bcrypt-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := VerifyPassword("bcrypt-pass", string(hashBytes))
	if err != nil || !ok {
		t.Fatalf("expected bcrypt verify success, ok=%v err=%v", ok, err)
	}
	ok, err = VerifyPassword("nope", string(hashBytes))
	if err != nil || ok {
		t.Fatalf("expected bcrypt verify failure, ok=%v err=%v", ok, err)
	}
}

func TestSessionLifecycleAndExpiration(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hash, err := HashPassword("admin-secret")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	svc := NewService(st, "admin", hash, strings.Repeat("k", 32), 2*time.Hour)
	svc.SetClock(func() time.Time { return now })

	if _, _, err := svc.Login(ctx, "admin", "bad"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
	if _, _, err := svc.Login(ctx, "other", "admin-secret"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials for wrong user, got %v", err)
	}

	token, info, err := svc.Login(ctx, "admin", "admin-secret")
	if err != nil {
		t.Fatalf("login failed: %v", err)
	}
	if info.CSRFToken == "" || token == "" {
		t.Fatalf("expected non-empty tokens")
	}

	got, err := svc.ValidateSession(ctx, token)
	if err != nil {
		t.Fatalf("ValidateSession failed: %v", err)
	}
	if !ValidateCSRF(got.CSRFToken, info.CSRFToken) {
		t.Fatalf("CSRF verification failed")
	}
	if ValidateCSRF(got.CSRFToken, "wrong-csrf") {
		t.Fatalf("expected wrong CSRF rejection")
	}

	// Advance clock past expiration.
	now = now.Add(3 * time.Hour)
	if _, err := svc.ValidateSession(ctx, token); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("expected ErrInvalidSession after expiry, got %v", err)
	}

	// Logout revokes immediately.
	token2, _, err := svc.Login(ctx, "admin", "admin-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Logout(ctx, token2); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ValidateSession(ctx, token2); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("expected ErrInvalidSession after logout, got %v", err)
	}
}

func TestLoginRateLimiter(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	rl := NewLoginRateLimiter(3, 10*time.Minute)
	rl.SetClock(func() time.Time { return now })

	for i := 0; i < 3; i++ {
		if ok, _ := rl.Allow("1.2.3.4"); !ok {
			t.Fatalf("attempt %d should be allowed", i)
		}
		rl.RecordFailure("1.2.3.4")
	}
	if ok, retry := rl.Allow("1.2.3.4"); ok || retry <= 0 {
		t.Fatalf("expected rate limit block, got ok=%v retry=%v", ok, retry)
	}
	if ok, _ := rl.Allow("5.6.7.8"); !ok {
		t.Fatalf("different IP should not be blocked")
	}

	now = now.Add(11 * time.Minute)
	if ok, _ := rl.Allow("1.2.3.4"); !ok {
		t.Fatalf("expected block to expire after window")
	}

	rl.RecordFailure("1.2.3.4")
	rl.Reset("1.2.3.4")
	if ok, _ := rl.Allow("1.2.3.4"); !ok {
		t.Fatalf("expected reset to clear failures")
	}
}
