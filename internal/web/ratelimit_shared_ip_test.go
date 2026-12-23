package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiterReleaseKeepsOtherAttempts(t *testing.T) {
	l := NewRateLimiter(2, time.Minute)
	l.TryAcquire("ip") // a failure by someone else
	if !l.TryAcquire("ip") {
		t.Fatal("second attempt should fit")
	}
	l.Release("ip") // the second attempt succeeded
	if !l.TryAcquire("ip") {
		t.Fatal("released attempt must be available again")
	}
	if l.TryAcquire("ip") {
		t.Fatal("the earlier failure must still count")
	}
	l.Release("unknown") // must not panic
}

func TestAuthenticatedLimitIsPerUserNotPerIP(t *testing.T) {
	h := PublicRateLimitMiddleware(NewRateLimiter(1, time.Minute), NewRateLimiter(1, time.Minute))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	get := func(userID int64) int {
		r := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
		r.RemoteAddr = "198.51.100.10:1234"
		r = r.WithContext(WithPrincipal(r.Context(), &Principal{UserID: userID, Status: "active"}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if got := get(1); got != http.StatusOK {
		t.Fatalf("user 1 = %d, want 200", got)
	}
	if got := get(1); got != http.StatusTooManyRequests {
		t.Fatalf("user 1 over quota = %d, want 429", got)
	}
	if got := get(2); got != http.StatusOK {
		t.Fatalf("user 2 on the same IP = %d, want 200", got)
	}
}
