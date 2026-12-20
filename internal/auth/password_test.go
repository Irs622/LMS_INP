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

func TestVerifyPassword_RejectsExtremeArgonParams(t *testing.T) {
	// A tampered stored hash must be rejected before Argon2 allocates memory.
	salt := "c2FsdHNhbHRzYWx0c2FsdA"                      // 16 bytes, raw base64
	hash := "aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGhhc2g" // 32 bytes, raw base64
	cases := map[string]string{
		"huge memory":  "$argon2id$v=19$m=4294967295,t=2,p=2$" + salt + "$" + hash,
		"memory above": "$argon2id$v=19$m=1048576,t=2,p=2$" + salt + "$" + hash,
		"huge time":    "$argon2id$v=19$m=65536,t=999,p=2$" + salt + "$" + hash,
		"many threads": "$argon2id$v=19$m=65536,t=2,p=255$" + salt + "$" + hash,
		"tiny memory":  "$argon2id$v=19$m=8,t=2,p=2$" + salt + "$" + hash,
		"duplicate m":  "$argon2id$v=19$m=65536,m=65536,t=2,p=2$" + salt + "$" + hash,
		"short salt":   "$argon2id$v=19$m=65536,t=2,p=2$c2FsdA$" + hash,
		"short hash":   "$argon2id$v=19$m=65536,t=2,p=2$" + salt + "$aGFzaA",
	}
	for name, encoded := range cases {
		t.Run(name, func(t *testing.T) {
			ok, err := VerifyPassword(context.Background(), "anything", encoded)
			if ok || err == nil {
				t.Fatalf("expected rejection of extreme params, got ok=%v err=%v", ok, err)
			}
		})
	}
}
