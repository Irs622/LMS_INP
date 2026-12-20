package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a-h/templ"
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

func TestLoginRateLimiter_HardCapEviction(t *testing.T) {
	lim := newLoginRateLimiterWithCap(2, time.Minute, 3)

	lim.RecordFailure("ip:1")
	time.Sleep(2 * time.Millisecond)
	lim.RecordFailure("ip:2")
	time.Sleep(2 * time.Millisecond)
	lim.RecordFailure("ip:3")
	time.Sleep(2 * time.Millisecond)
	lim.RecordFailure("ip:4")
	time.Sleep(2 * time.Millisecond)
	lim.RecordFailure("ip:5")

	if len(lim.attempts) != 3 {
		t.Fatalf("expected map size capped at 3, got %d", len(lim.attempts))
	}
	if _, exists := lim.attempts["ip:1"]; exists {
		t.Fatal("expected oldest key ip:1 to be evicted")
	}
	if _, exists := lim.attempts["ip:2"]; exists {
		t.Fatal("expected second oldest key ip:2 to be evicted")
	}
	for _, k := range []string{"ip:3", "ip:4", "ip:5"} {
		if _, exists := lim.attempts[k]; !exists {
			t.Fatalf("expected newer key %s to remain tracked", k)
		}
	}

	// Recording beyond maxAttempts on a tracked key must cap slice length and block Allow.
	lim.RecordFailure("ip:5")
	lim.RecordFailure("ip:5")
	if len(lim.attempts["ip:5"]) != 2 {
		t.Fatalf("expected per-key slice capped at maxAttempts=2, got %d", len(lim.attempts["ip:5"]))
	}
	if lim.Allow("ip:5") {
		t.Fatal("expected ip:5 to be blocked after reaching maxAttempts")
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
	instructor := &Principal{UserID: 7, Status: "active", Roles: []string{RoleInstructor}, CSRFToken: validToken}
	reqMulti = reqMulti.WithContext(WithPrincipal(reqMulti.Context(), instructor))
	recMulti := httptest.NewRecorder()
	nextOK.ServeHTTP(recMulti, reqMulti)
	if recMulti.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid multipart POST, got %d", recMulti.Code)
	}
}

func TestCSRFMiddleware_BodyLimitRegardlessOfTokenSource(t *testing.T) {
	mw := CSRFMiddleware(false)
	nextOK := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	validToken := strings.Repeat("a", 64)

	// 1. Header token (HTMX path) must not skip the body cap.
	bigBody := "data=" + strings.Repeat("x", int(maxFormBodyBytes)+1024)
	reqHeader := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(bigBody))
	reqHeader.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqHeader.Header.Set("X-CSRF-Token", validToken)
	reqHeader.AddCookie(&http.Cookie{Name: anonCSRFCookieName, Value: validToken})
	recHeader := httptest.NewRecorder()
	nextOK.ServeHTTP(recHeader, reqHeader)
	if recHeader.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized header-token POST, got %d", recHeader.Code)
	}

	// 2. Large multipart to a non-upload route is capped at form size.
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	_ = writer.WriteField("csrf_token", validToken)
	part, err := writer.CreateFormFile("file", "big.bin")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	_, _ = part.Write([]byte(strings.Repeat("x", int(maxFormBodyBytes)+1024)))
	_ = writer.Close()

	reqNonUpload := httptest.NewRequest(http.MethodPost, "/register", &buf)
	reqNonUpload.Header.Set("Content-Type", writer.FormDataContentType())
	reqNonUpload.AddCookie(&http.Cookie{Name: anonCSRFCookieName, Value: validToken})
	recNonUpload := httptest.NewRecorder()
	nextOK.ServeHTTP(recNonUpload, reqNonUpload)
	if recNonUpload.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for large multipart to non-upload route, got %d", recNonUpload.Code)
	}

	// 3. A learner cannot make the middleware parse a material-upload body:
	// the form token is never read, so the request is rejected with 403.
	var buf2 bytes.Buffer
	writer2 := multipart.NewWriter(&buf2)
	_ = writer2.WriteField("csrf_token", validToken)
	part2, err := writer2.CreateFormFile("file", "materi.pdf")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	_, _ = part2.Write([]byte("hello"))
	_ = writer2.Close()

	reqLearner := httptest.NewRequest(http.MethodPost, "/manage/lessons/1/materials", &buf2)
	reqLearner.Header.Set("Content-Type", writer2.FormDataContentType())
	learner := &Principal{UserID: 9, Status: "active", Roles: []string{RoleLearner}, CSRFToken: validToken}
	reqLearner = reqLearner.WithContext(WithPrincipal(reqLearner.Context(), learner))
	recLearner := httptest.NewRecorder()
	nextOK.ServeHTTP(recLearner, reqLearner)
	if recLearner.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for learner material upload, got %d", recLearner.Code)
	}
	if reqLearner.MultipartForm != nil {
		t.Fatal("multipart body must not be parsed for a learner")
	}

	// 4. Legitimate thumbnail upload by an admin still passes.
	var buf3 bytes.Buffer
	writer3 := multipart.NewWriter(&buf3)
	_ = writer3.WriteField("csrf_token", validToken)
	part3, err := writer3.CreateFormFile("thumbnail", "thumb.png")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	_, _ = part3.Write([]byte("png-bytes"))
	_ = writer3.Close()

	reqThumb := httptest.NewRequest(http.MethodPost, "/admin/courses/3", &buf3)
	reqThumb.Header.Set("Content-Type", writer3.FormDataContentType())
	admin := &Principal{UserID: 1, Status: "active", Roles: []string{RoleLearningAdmin}, CSRFToken: validToken}
	reqThumb = reqThumb.WithContext(WithPrincipal(reqThumb.Context(), admin))
	recThumb := httptest.NewRecorder()
	nextOK.ServeHTTP(recThumb, reqThumb)
	if recThumb.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin thumbnail upload, got %d", recThumb.Code)
	}
}

func TestTrustedRealIP(t *testing.T) {
	trusted := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("::1/128"),
	}

	captureIP := func(mw func(http.Handler) http.Handler, req *http.Request) string {
		var got string
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = ClientIP(r)
			w.WriteHeader(http.StatusOK)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return got
	}

	mw := TrustedRealIP(trusted)

	t.Run("untrusted peer cannot spoof forwarding headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.RemoteAddr = "198.51.100.77:54321"
		req.Header.Set("X-Real-IP", "10.0.0.1")
		req.Header.Set("X-Forwarded-For", "1.1.1.1, 2.2.2.2")
		req.Header.Set("True-Client-IP", "3.3.3.3")
		if got := captureIP(mw, req); got != "198.51.100.77" {
			t.Fatalf("expected peer IP 198.51.100.77, got %q", got)
		}
	})

	t.Run("trusted peer prefers valid X-Real-IP over spoofed XFF", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.RemoteAddr = "127.0.0.1:41234"
		req.Header.Set("X-Real-IP", "203.0.113.5")
		req.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.5")
		if got := captureIP(mw, req); got != "203.0.113.5" {
			t.Fatalf("expected 203.0.113.5, got %q", got)
		}
	})

	t.Run("trusted peer walks XFF right-to-left and skips spoofed left entries", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.RemoteAddr = "127.0.0.1:41234"
		req.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.5")
		if got := captureIP(mw, req); got != "203.0.113.5" {
			t.Fatalf("expected 203.0.113.5, got %q", got)
		}
	})

	t.Run("trusted peer skips chained trusted proxy in XFF", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.RemoteAddr = "[::1]:41234"
		req.Header.Set("X-Forwarded-For", "198.51.100.2, 127.0.0.1")
		if got := captureIP(mw, req); got != "198.51.100.2" {
			t.Fatalf("expected 198.51.100.2, got %q", got)
		}
	})

	t.Run("trusted peer with malformed header keeps peer IP", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.RemoteAddr = "127.0.0.1:41234"
		req.Header.Set("X-Real-IP", "invalid-ip")
		req.Header.Set("X-Forwarded-For", "203.0.113.5, garbage")
		if got := captureIP(mw, req); got != "127.0.0.1" {
			t.Fatalf("expected fallback to 127.0.0.1, got %q", got)
		}
	})
}

func TestRequestTimeout(t *testing.T) {
	mw := RequestTimeout(30*time.Second, 5*time.Minute)

	captureRemaining := func(req *http.Request) time.Duration {
		var rem time.Duration
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			deadline, ok := r.Context().Deadline()
			if !ok {
				t.Fatal("expected request context to have deadline")
			}
			rem = time.Until(deadline)
			w.WriteHeader(http.StatusOK)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rem
	}

	reqPage := httptest.NewRequest(http.MethodGet, "/courses", nil)
	if rem := captureRemaining(reqPage); rem > 31*time.Second || rem < 25*time.Second {
		t.Fatalf("expected ~30s deadline for regular page, got %v", rem)
	}

	reqUpload := httptest.NewRequest(http.MethodPost, "/manage/lessons/1/materials", nil)
	reqUpload.Header.Set("Content-Type", "multipart/form-data; boundary=abc")
	if rem := captureRemaining(reqUpload); rem < 4*time.Minute {
		t.Fatalf("expected ~5m deadline for multipart upload, got %v", rem)
	}

	reqDownload := httptest.NewRequest(http.MethodGet, "/materials/1/download", nil)
	if rem := captureRemaining(reqDownload); rem < 4*time.Minute {
		t.Fatalf("expected ~5m deadline for download, got %v", rem)
	}
}

func TestRenderBuffersComponentErrors(t *testing.T) {
	broken := templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		_, _ = io.WriteString(w, "partial-secret-html")
		return errors.New("boom")
	})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	rec := httptest.NewRecorder()
	Render(rec, req, http.StatusOK, broken)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "partial-secret-html") {
		t.Fatalf("partial HTML leaked: %s", rec.Body.String())
	}
}

func TestRateLimiterTryAcquireAtomic(t *testing.T) {
	limiter := NewRateLimiter(10, time.Minute)
	var wg sync.WaitGroup
	var allowed int64
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if limiter.TryAcquire("k") {
				atomic.AddInt64(&allowed, 1)
			}
		}()
	}
	wg.Wait()
	if allowed != 10 {
		t.Fatalf("TryAcquire allowed %d concurrent, want exactly 10", allowed)
	}
	if limiter.RetryAfter("k") <= 0 {
		t.Fatalf("RetryAfter must be positive when limited")
	}
}

func TestRedactSensitivePath(t *testing.T) {
	cases := map[string]string{
		"/verify/abc123":                     "/verify/[redacted]",
		"/api/v1/certificates/verify/abc123": "/api/v1/certificates/verify/[redacted]",
		"/verify":                            "/verify",
		"/courses/ai-dasar":                  "/courses/ai-dasar",
	}
	for in, want := range cases {
		if got := RedactSensitivePath(in); got != want {
			t.Errorf("RedactSensitivePath(%q) = %q, want %q", in, got, want)
		}
	}
}
