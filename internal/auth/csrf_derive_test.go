package auth

import "testing"

func TestDeriveCSRFToken(t *testing.T) {
	a := deriveCSRFToken("raw-session-token-a")
	if a == "" || a != deriveCSRFToken("raw-session-token-a") {
		t.Fatal("derivation must be deterministic and non-empty")
	}
	if a == deriveCSRFToken("raw-session-token-b") {
		t.Fatal("different sessions must derive different CSRF tokens")
	}
	if a == hashToken("raw-session-token-a") {
		t.Fatal("CSRF token must differ from stored session token hash")
	}
}
