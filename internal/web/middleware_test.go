package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLoginRateLimiter(t *testing.T) {
	lim := NewLoginRateLimiter(3, time.Minute)
	key := "ip:127.0.0.1"

	for i := 0; i < 3; i++ {
		if !lim.Allow(key) {
			t.Fatalf("expected attempt %d to be allowed", i+1)
		}
		lim.RecordFailure(key)
	}
	if lim.Allow(key) {
		t.Fatal("expected 4th attempt to be blocked")
	}

	lim.Reset(key)
	if !lim.Allow(key) {
		t.Fatal("expected attempt to be allowed after Reset")
	}
}

func TestPrincipalRolesAndRBACMiddleware(t *testing.T) {
	learner := &Principal{UserID: 10, Status: "active", Roles: []string{RoleLearner}}
	if learner.IsAdmin() {
		t.Fatal("learner should not be admin")
	}
	if !learner.HasRole(RoleLearner) || learner.HasRole(RoleSuperAdmin) {
		t.Fatal("unexpected HasRole result")
	}

	admin := &Principal{UserID: 1, Status: "active", Roles: []string{RoleLearningAdmin}}
	if !admin.IsAdmin() {
		t.Fatal("learning_admin should be admin")
	}

	handler := RequireRole(RoleSuperAdmin)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/admin/roles", nil)
	req = req.WithContext(WithPrincipal(req.Context(), admin))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for learning_admin on super_admin route, got %d", rec.Code)
	}
}
