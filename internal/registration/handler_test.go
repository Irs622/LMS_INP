package registration

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/web"
)

// TestSubmitRegister_RateLimitedBeforeService proves excess public registration
// attempts are rejected with 429 before the service (and its Argon2id hashing)
// is invoked: the handler is built with a nil service, so reaching it would panic.
func TestSubmitRegister_RateLimitedBeforeService(t *testing.T) {
	limiter := web.NewRateLimiter(2, time.Hour)
	limiter.RecordFailure("register-ip:203.0.113.9")
	limiter.RecordFailure("register-ip:203.0.113.9")

	h := &Handler{svc: nil, rateLimiter: limiter}

	form := url.Values{
		"full_name":         {"Penyerang"},
		"email":             {"spam@example.test"},
		"password":          {"Password123!"},
		"password_confirm":  {"Password123!"},
		"organization_name": {"PT Spam"},
	}
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "203.0.113.9:54321"
	rec := httptest.NewRecorder()

	h.submitRegister(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for rate-limited registration, got %d", rec.Code)
	}
}

// TestSubmitRegister_RateLimitedByIPEmail covers the IP+email key: the same
// source flooding one email is limited, but the victim registering from a
// different IP is not locked out by the attacker's attempts.
func TestSubmitRegister_RateLimitedByIPEmail(t *testing.T) {
	limiter := web.NewRateLimiter(1, time.Hour)
	limiter.RecordFailure("register-ipemail:198.51.100.23:target@example.test")

	h := &Handler{svc: nil, rateLimiter: limiter}

	form := url.Values{
		"full_name":        {"Penyerang"},
		"email":            {"Target@Example.Test"},
		"password":         {"Password123!"},
		"password_confirm": {"Password123!"},
	}
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "198.51.100.23:54321"
	rec := httptest.NewRecorder()

	h.submitRegister(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for IP+email-rate-limited registration, got %d", rec.Code)
	}

	// Same email from another IP: not limited (reaches validation, 422 for
	// the deliberately mismatched confirmation, proving no email lockout).
	h2 := &Handler{svc: NewService(nil), rateLimiter: limiter}
	form.Set("password_confirm", "Different123!")
	req2 := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.RemoteAddr = "198.51.100.99:54321"
	rec2 := httptest.NewRecorder()
	h2.submitRegister(rec2, req2)
	if rec2.Code == http.StatusTooManyRequests {
		t.Fatalf("victim email locked out from a different IP: got 429")
	}
}
