package auth

import (
	"context"
	"strings"
	"testing"
)

func TestHashAndVerifyPassword(t *testing.T) {
	ctx := context.Background()
	encoded, err := HashPassword(ctx, "RahasiaInpartner!2026")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$v=19$") {
		t.Fatalf("unexpected PHC format: %q", encoded)
	}

	ok, err := VerifyPassword(ctx, "RahasiaInpartner!2026", encoded)
	if err != nil {
		t.Fatalf("VerifyPassword valid: %v", err)
	}
	if !ok {
		t.Fatal("expected valid password to match")
	}

	ok, err = VerifyPassword(ctx, "SalahPassword", encoded)
	if err != nil {
		t.Fatalf("VerifyPassword invalid: %v", err)
	}
	if ok {
		t.Fatal("expected wrong password to fail")
	}
}

func TestVerifyPassword_MalformedHash(t *testing.T) {
	_, err := VerifyPassword(context.Background(), "anything", "$bcrypt$bad")
	if err == nil {
		t.Fatal("expected error for malformed hash")
	}
}

func TestHashPassword_CancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := HashPassword(ctx, "secret"); err == nil {
		t.Fatal("expected error when context is cancelled")
	}
}
