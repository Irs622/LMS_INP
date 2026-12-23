package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBodyLimitAllowsAvatarUpload(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/profile/avatar", nil)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=abc")

	if got := bodyLimitForRequest(req); got != maxAvatarBodyBytes {
		t.Fatalf("avatar body limit = %d, want %d", got, maxAvatarBodyBytes)
	}
	if mayUseLargeUploadRoute(nil, req, nil) {
		t.Fatal("anonymous user must not use avatar upload route")
	}
	if !mayUseLargeUploadRoute(&Principal{UserID: 7, Status: "active"}, req, nil) {
		t.Fatal("authenticated user must be allowed to reach avatar upload route")
	}
}

func TestPublicRateLimitIgnoresFakeSessionCookie(t *testing.T) {
	anon := NewRateLimiter(1, time.Minute)
	authed := NewRateLimiter(10, time.Minute)
	h := PublicRateLimitMiddleware(anon, authed)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// First anonymous request with a fake session cookie hits the anon bucket.
	r1 := httptest.NewRequest(http.MethodGet, "/courses", nil)
	r1.RemoteAddr = "198.51.100.10:1234"
	r1.AddCookie(&http.Cookie{Name: "fake_session", Value: "bypass"})
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, r1)
	if w1.Code != http.StatusOK {
		t.Fatalf("first anon request status = %d, want 200", w1.Code)
	}

	// Second request with the same fake cookie must be rate limited (429).
	r2 := httptest.NewRequest(http.MethodGet, "/courses", nil)
	r2.RemoteAddr = "198.51.100.10:1234"
	r2.AddCookie(&http.Cookie{Name: "fake_session", Value: "bypass"})
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusTooManyRequests {
		t.Fatalf("second anon request with fake cookie status = %d, want 429", w2.Code)
	}

	// A validated Principal uses the authed bucket even after anon is exhausted.
	r3 := httptest.NewRequest(http.MethodGet, "/courses", nil)
	r3.RemoteAddr = "198.51.100.10:1234"
	r3 = r3.WithContext(WithPrincipal(r3.Context(), &Principal{UserID: 1, Status: "active"}))
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, r3)
	if w3.Code != http.StatusOK {
		t.Fatalf("authenticated request status = %d, want 200", w3.Code)
	}
}

func TestAvatarVersionMatchesAvatarURL(t *testing.T) {
	v := AvatarVersion("avatars/abc123.jpg")
	if v == "" {
		t.Fatal("AvatarVersion returned empty string")
	}
	u := AvatarURL(42, "avatars/abc123.jpg")
	want := "/users/42/avatar?v=" + v
	if u != want {
		t.Fatalf("AvatarURL = %q, want %q", u, want)
	}
	if !strings.HasSuffix(u, "?v="+v) {
		t.Fatalf("AvatarURL %q does not end with exact version token", u)
	}
}

func TestSecurityHeadersVerifyReferrerPolicy(t *testing.T) {
	h := SecurityHeaders(false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cases := []struct {
		path string
		want string
	}{
		{"/verify", "no-referrer"},
		{"/verify/secret-token-123", "no-referrer"},
		{"/api/v1/certificates/verify/secret-token-123", "no-referrer"},
		{"/courses", "strict-origin-when-cross-origin"},
		{"/verify-other", "strict-origin-when-cross-origin"},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Referrer-Policy"); got != tc.want {
			t.Fatalf("path %q Referrer-Policy = %q, want %q", tc.path, got, tc.want)
		}
		if got := rec.Header().Get("Permissions-Policy"); got == "" {
			t.Fatalf("path %q missing Permissions-Policy header", tc.path)
		}
		if got := rec.Header().Get("Cross-Origin-Opener-Policy"); got != "same-origin" {
			t.Fatalf("path %q COOP = %q, want same-origin", tc.path, got)
		}
		if got := rec.Header().Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
			t.Fatalf("path %q CORP = %q, want same-origin", tc.path, got)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "object-src 'none'") {
			t.Fatalf("path %q CSP missing object-src 'none': %q", tc.path, csp)
		}
	}
}

func TestIsCrossSiteFetch(t *testing.T) {
	cases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{"none", false},
		{"same-origin", false},
		{"same-site", false},
		{"cross-site", true},
		{"CROSS-SITE", true},
		{" cross-site ", true},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/materials/1/download", nil)
		if tc.header != "" {
			req.Header.Set("Sec-Fetch-Site", tc.header)
		}
		if got := IsCrossSiteFetch(req); got != tc.want {
			t.Errorf("Sec-Fetch-Site=%q: got %v, want %v", tc.header, got, tc.want)
		}
	}
}

func TestPublicRateLimitBoundsPostRequests(t *testing.T) {
	h := PublicRateLimitMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for i := 0; i < 240; i++ {
		req := httptest.NewRequest(http.MethodPost, "/enroll", nil)
		req.RemoteAddr = "203.0.113.5:1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("anon POST %d status = %d, want 200", i+1, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/enroll", nil)
	req.RemoteAddr = "203.0.113.5:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("241st anon POST status = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 429 POST response")
	}

	// Authenticated user on same IP gets its own user+IP POST bucket.
	authedReq := httptest.NewRequest(http.MethodPost, "/enroll", nil)
	authedReq.RemoteAddr = "203.0.113.5:1234"
	authedReq = authedReq.WithContext(WithPrincipal(authedReq.Context(), &Principal{UserID: 42, Status: "active"}))
	authedRec := httptest.NewRecorder()
	h.ServeHTTP(authedRec, authedReq)
	if authedRec.Code != http.StatusOK {
		t.Fatalf("authed POST status = %d, want 200", authedRec.Code)
	}
}

func TestRateLimitIPNormalization(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"203.0.113.7", "203.0.113.7"},
		{"::ffff:203.0.113.7", "203.0.113.7"},
		{"2001:db8:abcd:0012::1", "2001:db8:abcd:12::/64"},
		{"2001:db8:abcd:0012:ffff:ffff:ffff:ffff", "2001:db8:abcd:12::/64"},
	}
	for _, tc := range cases {
		if got := RateLimitIP(tc.in); got != tc.want {
			t.Errorf("RateLimitIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAllowedErrorBanner(t *testing.T) {
	if got := AllowedErrorBanner("already_enrolled"); got == "" {
		t.Fatal("expected allowlisted error code to return a message")
	}
	if got := AllowedErrorBanner("Your account is hacked, call 123"); got != "" {
		t.Fatalf("expected arbitrary free text to be dropped, got %q", got)
	}
}
