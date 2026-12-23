package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/web"
)

// Retrying an account that is already locked must not use up the IP quota
// shared by everyone behind the same public address.
func TestLockedAccountRetriesDoNotLockTheIP(t *testing.T) {
	h := NewHandler(nil, web.NewLoginRateLimiter(1, time.Minute), "s", time.Hour, false)
	h.rateLimiter.TryAcquire("ipemail:198.51.100.7:locked@example.test")

	for i := 0; i < loginIPAttempts+10; i++ {
		form := url.Values{"email": {"locked@example.test"}, "password": {"x"}}
		r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = "198.51.100.7:1234"
		w := httptest.NewRecorder()
		h.submitLogin(w, r) // the nil service proves no credentials were checked
		if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
			t.Fatalf("attempt %d = %d, want 429 with Retry-After", i, w.Code)
		}
	}
	if !h.ipLimiter.Allow("ip:198.51.100.7") {
		t.Fatal("the shared IP is locked out")
	}
}
