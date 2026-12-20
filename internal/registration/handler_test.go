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

// TestSubmitRegister_RateLimitedByEmail covers the per-email key: rotating IPs
// cannot flood the approval queue for one target email either.
func TestSubmitRegister_RateLimitedByEmail(t *testing.T) {
	limiter := web.NewRateLimiter(1, time.Hour)
	limiter.RecordFailure("register-email:target@example.test")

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
		t.Fatalf("expected 429 for email-rate-limited registration, got %d", rec.Code)
	}
}
