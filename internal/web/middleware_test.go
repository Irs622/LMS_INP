package web

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestLoginRateLimiter_Cleanup(t *testing.T) {
	lim := NewLoginRateLimiter(3, 10*time.Millisecond)
	lim.RecordFailure("ip:10.0.0.1")

	time.Sleep(20 * time.Millisecond)
	removed := lim.Cleanup()
	if removed != 1 {
		t.Fatalf("expected 1 removed key, got %d", removed)
	}
	if len(lim.attempts) != 0 {
		t.Fatalf("expected attempts map to be empty after Cleanup, got %d", len(lim.attempts))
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

func TestCSRFMiddleware_BodySizeAndMultipart(t *testing.T) {
	mw := CSRFMiddleware(false)
	nextOK := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	validToken := strings.Repeat("a", 64)

	// 1. Oversized non-multipart POST returns 413 Request Entity Too Large.
	bigBody := "csrf_token=" + validToken + "&data=" + strings.Repeat("x", int(maxFormBodyBytes)+1024)
	reqBig := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(bigBody))
	reqBig.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBig.AddCookie(&http.Cookie{Name: anonCSRFCookieName, Value: validToken})
	recBig := httptest.NewRecorder()
	nextOK.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized form POST, got %d", recBig.Code)
	}

	// 2. Valid multipart POST with matching csrf_token passes through.
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("csrf_token", validToken); err != nil {
		t.Fatalf("write csrf_token field: %v", err)
	}
	part, err := writer.CreateFormFile("file", "test.txt")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	_, _ = part.Write([]byte("hello world"))
	_ = writer.Close()

	reqMulti := httptest.NewRequest(http.MethodPost, "/manage/lessons/1/materials", &buf)
	reqMulti.Header.Set("Content-Type", writer.FormDataContentType())
	reqMulti.AddCookie(&http.Cookie{Name: anonCSRFCookieName, Value: validToken})
	recMulti := httptest.NewRecorder()
	nextOK.ServeHTTP(recMulti, reqMulti)
	if recMulti.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid multipart POST, got %d", recMulti.Code)
	}
}
