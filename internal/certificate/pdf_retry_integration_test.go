package certificate

// Integration tests for honest manual issuance and the PDF render
// claim/retry machinery (migration 00005). Only runs against a
// TEST_DATABASE_URL ending in _test (see internal/testdb).
//
// The generatePDF seam and a fake pdfStore let these tests block a render
// mid-flight and observe exactly which files were saved/deleted, without
// touching pdf.go. Tests must not run in parallel: generatePDF is a
// package-level seam.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const certTestAdminPassword = "CertTestAdmin123!"

// fakePDFStore records saved files so tests can assert no orphans remain.
type fakePDFStore struct {
	mu    sync.Mutex
	files map[string][]byte
	seq   int
}

func newFakePDFStore() *fakePDFStore {
	return &fakePDFStore{files: map[string][]byte{}}
}

func (f *fakePDFStore) Save(bucket, ext string, r io.Reader) (string, int64, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return "", 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	key := fmt.Sprintf("%s/fake-%d%s", bucket, f.seq, ext)
	f.files[key] = b
	return key, int64(len(b)), nil
}

func (f *fakePDFStore) Open(storageKey string) (*os.File, error) {
	return nil, ErrPDFNotAvailable
}

func (f *fakePDFStore) Delete(storageKey string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, storageKey)
	return nil
}

func (f *fakePDFStore) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := make([]string, 0, len(f.files))
	for k := range f.files {
		keys = append(keys, k)
	}
	return keys
}

type certTestEnv struct {
	pool    *pgxpool.Pool
	svc     *Service
	store   *fakePDFStore
	adminID int64
	prefix  string
	seq     int
}

func setupCertTestEnv(t *testing.T) *certTestEnv {
	t.Helper()
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect database: %v", err)
	}
	prefix := fmt.Sprintf("certt_%d_", time.Now().UnixNano())
	env := &certTestEnv{pool: pool, store: newFakePDFStore(), prefix: prefix}
	env.svc = NewService(pool, nil, "http://127.0.0.1:8080", time.UTC)
	env.svc.store = env.store
	env.adminID = env.insertUser(t, "admin")
	// Service-level authorization (Batch 4): manual issue/retry/revoke
	// require an active admin actor and revoke requires re-auth, so the
	// fixture admin gets the learning_admin role and a real password hash.
	adminHash, err := auth.HashPassword(ctx, certTestAdminPassword)
	if err != nil {
		t.Fatalf("hash cert test admin password: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE users SET password_hash = $1, category = 'internal' WHERE id = $2
	`, adminHash, env.adminID); err != nil {
		t.Fatalf("set cert test admin password: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1, id FROM roles WHERE code = 'learning_admin'
		ON CONFLICT DO NOTHING
	`, env.adminID); err != nil {
		t.Fatalf("grant cert test admin role: %v", err)
	}

	t.Cleanup(func() {
		cCtx, cCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cCancel()
		pat := prefix + "%"
		// audit_logs is append-only (migration 00010): rows stay; actor nullifies via FK on user delete.
		_, _ = pool.Exec(cCtx, `DELETE FROM certificates WHERE enrollment_id IN (
			SELECT e.id FROM enrollments e JOIN users u ON u.id = e.user_id WHERE u.email LIKE $1)`, pat)
		_, _ = pool.Exec(cCtx, `DELETE FROM enrollments WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, pat)
		_, _ = pool.Exec(cCtx, `DELETE FROM courses WHERE code LIKE $1`, strings.ToUpper(pat))
		_, _ = pool.Exec(cCtx, `DELETE FROM user_roles WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, pat)
		_, _ = pool.Exec(cCtx, `DELETE FROM users WHERE email LIKE $1`, pat)
		pool.Close()
	})
	return env
}

func (e *certTestEnv) insertUser(t *testing.T, suffix string) int64 {
	t.Helper()
	var id int64
	err := e.pool.QueryRow(context.Background(), `
		INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1, 'x', 'Pengguna Uji', 'external', 'active', 'PT Uji')
		RETURNING id`, e.prefix+suffix+"@test.inpartner.local").Scan(&id)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	return id
}

// completedEnrollment creates a fresh learner+course+completed enrollment.
func (e *certTestEnv) completedEnrollment(t *testing.T) (learnerID, enrollmentID int64) {
	t.Helper()
	e.seq++
	learnerID = e.insertUser(t, fmt.Sprintf("lrn%d", e.seq))
	var courseID int64
	code := strings.ToUpper(fmt.Sprintf("%sc%d", e.prefix, e.seq))
	slug := strings.ReplaceAll(strings.ToLower(code), "_", "-")
	err := e.pool.QueryRow(context.Background(), `
		INSERT INTO courses (code, slug, title, status)
		VALUES ($1, $2, 'Kursus Uji Sertifikat', 'published')
		RETURNING id`, code, slug).Scan(&courseID)
	if err != nil {
		t.Fatalf("insert course: %v", err)
	}
	err = e.pool.QueryRow(context.Background(), `
		INSERT INTO enrollments (user_id, course_id, status, completed_at)
		VALUES ($1, $2, 'completed', NOW())
		RETURNING id`, learnerID, courseID).Scan(&enrollmentID)
	if err != nil {
		t.Fatalf("insert enrollment: %v", err)
	}
	return learnerID, enrollmentID
}

// insertCertificate inserts a certificate row directly in the given state.
func (e *certTestEnv) insertCertificate(t *testing.T, enrollmentID int64, status, pdfStatus string) int64 {
	t.Helper()
	e.seq++
	token := fmt.Sprintf("%064x", time.Now().UnixNano()+int64(e.seq))
	number := fmt.Sprintf("INP/CERT/TEST/%d-%d", time.Now().UnixNano(), e.seq)
	var id int64
	var storageKey any
	if pdfStatus == "generated" {
		storageKey = fmt.Sprintf("certificates/existing-%d.pdf", e.seq)
	}
	revokedAt := "NULL"
	reason := ""
	if status == "revoked" {
		revokedAt = "NOW()"
		reason = "dicabut untuk uji"
	}
	q := fmt.Sprintf(`
		INSERT INTO certificates (
			enrollment_id, certificate_number, verification_token_hash,
			recipient_name_snapshot, course_title_snapshot,
			signatory_name_snapshot, signatory_title_snapshot,
			status, pdf_status, pdf_storage_key, revoked_at, revocation_reason)
		VALUES ($1, $2, $3, 'Peserta Uji', 'Kursus Uji Sertifikat',
		        'Direktur', 'Direktur', $4, $5, $6, %s, $7)
		RETURNING id`, revokedAt)
	err := e.pool.QueryRow(context.Background(), q,
		enrollmentID, number, HashVerificationToken(token), status, pdfStatus, storageKey, reason).Scan(&id)
	if err != nil {
		t.Fatalf("insert certificate: %v", err)
	}
	return id
}

type pdfState struct {
	status     string
	pdfStatus  string
	storageKey string
	attempt    int
	nextRetry  *time.Time
	claimToken string
	claimedAt  *time.Time
}

func (e *certTestEnv) state(t *testing.T, certID int64) pdfState {
	t.Helper()
	var st pdfState
	var key *string
	err := e.pool.QueryRow(context.Background(), `
		SELECT status, pdf_status, pdf_storage_key, pdf_attempt_count,
		       pdf_next_retry_at, pdf_claim_token, pdf_claimed_at
		FROM certificates WHERE id = $1`, certID).
		Scan(&st.status, &st.pdfStatus, &key, &st.attempt, &st.nextRetry, &st.claimToken, &st.claimedAt)
	if err != nil {
		t.Fatalf("read certificate state: %v", err)
	}
	if key != nil {
		st.storageKey = *key
	}
	return st
}

func (e *certTestEnv) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

// stubGeneratePDF swaps the render seam for the test and restores it after.
func stubGeneratePDF(t *testing.T, fn func(PDFData) ([]byte, error)) {
	t.Helper()
	orig := generatePDF
	generatePDF = fn
	t.Cleanup(func() { generatePDF = orig })
}

func okPDF(PDFData) ([]byte, error) { return []byte("%PDF-fake"), nil }

// IssueManual must be honest: fresh issuance, already-active (not claimed
// as fresh), revoked refused with 409 and never resurrected, and a failed
// first PDF render surfaced while the certificate stands.
func TestIssueManualOutcomes(t *testing.T) {
	env := setupCertTestEnv(t)
	ctx := context.Background()
	generateCalls := 0
	stubGeneratePDF(t, func(d PDFData) ([]byte, error) {
		generateCalls++
		return okPDF(d)
	})

	_, enrollID := env.completedEnrollment(t)
	res, err := env.svc.IssueManual(ctx, env.adminID, enrollID, "127.0.0.1")
	if err != nil {
		t.Fatalf("IssueManual fresh: %v", err)
	}
	if res.Outcome != IssueOutcomeIssued || res.PDFError != nil || res.CertificateID == 0 {
		t.Fatalf("fresh issuance result = %+v, want issued with PDF", res)
	}
	if st := env.state(t, res.CertificateID); st.pdfStatus != "generated" || st.attempt != 0 || st.claimToken != "" {
		t.Fatalf("after issuance state = %+v, want generated/attempt 0/no claim", st)
	}

	// Already active: same certificate, no re-issue, no re-render.
	callsBefore := generateCalls
	res2, err := env.svc.IssueManual(ctx, env.adminID, enrollID, "127.0.0.1")
	if err != nil {
		t.Fatalf("IssueManual already active: %v", err)
	}
	if res2.Outcome != IssueOutcomeAlreadyActive || res2.CertificateID != res.CertificateID {
		t.Fatalf("already-active result = %+v, want already_active same id", res2)
	}
	if generateCalls != callsBefore {
		t.Fatalf("already-active re-rendered PDF: calls %d -> %d", callsBefore, generateCalls)
	}

	// Revoked: refused, mapped to 409, and stays revoked.
	if err := env.svc.Revoke(ctx, env.adminID, res.CertificateID, "kesalahan data", "127.0.0.1", certTestAdminPassword); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	res3, err := env.svc.IssueManual(ctx, env.adminID, enrollID, "127.0.0.1")
	if !errors.Is(err, ErrAlreadyRevoked) {
		t.Fatalf("IssueManual revoked err = %v, want ErrAlreadyRevoked", err)
	}
	if res3.Outcome != IssueOutcomeRevoked {
		t.Fatalf("revoked outcome = %q, want %q", res3.Outcome, IssueOutcomeRevoked)
	}
	if got := mapErrorStatus(err); got != http.StatusConflict {
		t.Fatalf("revoked issue maps to %d, want 409", got)
	}
	if st := env.state(t, res.CertificateID); st.status != "revoked" {
		t.Fatalf("revoked certificate resurrected: %+v", st)
	}

	// Completion issuance must not resurrect it either.
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	id, isNew, err := env.svc.IssueOnCompletionTx(ctx, tx, enrollID)
	if err != nil || isNew || id != res.CertificateID {
		t.Fatalf("IssueOnCompletionTx revoked = (%d,%v,%v), want existing id, not new", id, isNew, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	if st := env.state(t, res.CertificateID); st.status != "revoked" {
		t.Fatalf("completion resurrected revoked certificate: %+v", st)
	}

	// Handler level: revoked -> 409 page, already-active -> distinct flash.
	h := &Handler{svc: env.svc}
	rec := postIssueManual(t, h, env.adminID, enrollID)
	if rec.Code != http.StatusConflict {
		t.Fatalf("handler issue revoked = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "tidak dapat diterbitkan ulang") {
		t.Fatalf("handler revoked body lacks clear message: %s", rec.Body.String())
	}

	_, enroll2 := env.completedEnrollment(t)
	if _, err := env.svc.IssueManual(ctx, env.adminID, enroll2, "127.0.0.1"); err != nil {
		t.Fatalf("IssueManual second enrollment: %v", err)
	}
	rec = postIssueManual(t, h, env.adminID, enroll2)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "flash=already_active") {
		t.Fatalf("handler already-active redirect = %q (code %d), want flash=already_active", loc, rec.Code)
	}
}

// A failed first render does not fail issuance, but is not swallowed: the
// result carries PDFError, the handler flashes issued_pdf_failed, and a
// retry is scheduled.
func TestIssueManualPDFRenderFailureSurfaced(t *testing.T) {
	env := setupCertTestEnv(t)
	ctx := context.Background()
	stubGeneratePDF(t, func(PDFData) ([]byte, error) {
		return nil, errors.New("render meledak")
	})

	_, enrollID := env.completedEnrollment(t)
	res, err := env.svc.IssueManual(ctx, env.adminID, enrollID, "127.0.0.1")
	if err != nil {
		t.Fatalf("IssueManual with failing PDF: %v", err)
	}
	if res.Outcome != IssueOutcomeIssued || res.PDFError == nil {
		t.Fatalf("result = %+v, want issued with PDFError set", res)
	}
	st := env.state(t, res.CertificateID)
	if st.status != "active" || st.pdfStatus != "failed" || st.attempt != 1 || st.nextRetry == nil {
		t.Fatalf("state = %+v, want active/failed/attempt 1/retry scheduled", st)
	}
	if d := time.Until(*st.nextRetry); d < 30*time.Second || d > 90*time.Second {
		t.Fatalf("first retry in %v, want ~1m", d)
	}

	// Second enrollment through the handler: issued, PDF failed, and the
	// verification link is shown once on the rendered page (never in a
	// redirect URL).
	_, enroll2 := env.completedEnrollment(t)
	h := &Handler{svc: env.svc, verifyLimiter: web.NewRateLimiter(30, time.Minute)}
	rec := postIssueManual(t, h, env.adminID, enroll2)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "PDF-nya gagal dibuat") ||
		!strings.Contains(body, "/verify/") {
		t.Fatalf("handler pdf-failed page = code %d, want 200 with PDF failure + one-time verify link; body=%s", rec.Code, body)
	}
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "/verify/") {
		t.Fatalf("verification token leaked into redirect Location %q", loc)
	}
}

func postIssueManual(t *testing.T, h *Handler, adminID, enrollmentID int64) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"enrollment_id": {fmt.Sprint(enrollmentID)}}
	req := httptest.NewRequest(http.MethodPost, "/admin/certificates/issue", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(web.WithPrincipal(req.Context(), &web.Principal{
		UserID: adminID, Status: "active", Roles: []string{web.RoleLearningAdmin},
	}))
	rec := httptest.NewRecorder()
	h.issueManual(rec, req)
	return rec
}

// blockingGenerate blocks its first call until released, so a test can hold
// a render claim open while racing other operations against it.
type blockingGenerate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	calls   int
}

func newBlockingGenerate() *blockingGenerate {
	return &blockingGenerate{entered: make(chan struct{}), release: make(chan struct{})}
}

func (b *blockingGenerate) fn(d PDFData) ([]byte, error) {
	b.mu.Lock()
	b.calls++
	first := b.calls == 1
	b.mu.Unlock()
	if first {
		b.once.Do(func() { close(b.entered) })
		<-b.release
	}
	return okPDF(d)
}

func (b *blockingGenerate) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

// Concurrent renders of one certificate: exactly one wins the claim, the
// losers (including a forced manual retry, which must respect the lease)
// get ErrPDFInProgress, and exactly one file exists afterwards.
func TestRenderPDFConcurrentSingleWinner(t *testing.T) {
	env := setupCertTestEnv(t)
	ctx := context.Background()
	block := newBlockingGenerate()
	stubGeneratePDF(t, block.fn)

	_, enrollID := env.completedEnrollment(t)
	certID := env.insertCertificate(t, enrollID, "active", "pending")

	done := make(chan error, 1)
	go func() { done <- env.svc.RenderPDF(ctx, certID) }()
	<-block.entered

	if err := env.svc.RenderPDF(ctx, certID); !errors.Is(err, ErrPDFInProgress) {
		t.Fatalf("concurrent RenderPDF err = %v, want ErrPDFInProgress", err)
	}
	if err := env.svc.RetryPDF(ctx, env.adminID, certID, "127.0.0.1"); !errors.Is(err, ErrPDFInProgress) {
		t.Fatalf("RetryPDF during lease err = %v, want ErrPDFInProgress", err)
	}
	if got := mapErrorStatus(ErrPDFInProgress); got != http.StatusServiceUnavailable {
		t.Fatalf("in-progress maps to %d, want 503", got)
	}

	close(block.release)
	if err := <-done; err != nil {
		t.Fatalf("winning RenderPDF: %v", err)
	}
	st := env.state(t, certID)
	if st.pdfStatus != "generated" || st.attempt != 0 || st.claimToken != "" || st.nextRetry != nil {
		t.Fatalf("state after render = %+v, want generated/reset/no claim", st)
	}
	if keys := env.store.keys(); len(keys) != 1 || keys[0] != st.storageKey {
		t.Fatalf("store keys = %v, want exactly [%s] (no orphans)", keys, st.storageKey)
	}
	if block.callCount() != 1 {
		t.Fatalf("generate called %d times, want 1", block.callCount())
	}

	// Generated is terminal for both paths.
	if err := env.svc.RenderPDF(ctx, certID); !errors.Is(err, ErrPDFAlreadyGenerated) {
		t.Fatalf("RenderPDF generated err = %v, want ErrPDFAlreadyGenerated", err)
	}
	if err := env.svc.RetryPDF(ctx, env.adminID, certID, "127.0.0.1"); !errors.Is(err, ErrPDFAlreadyGenerated) {
		t.Fatalf("RetryPDF generated err = %v, want ErrPDFAlreadyGenerated (409)", err)
	}
}

// Render racing revoke: revoke clears the claim, so the in-flight render
// cannot publish its PDF; the file is deleted and the certificate stays
// revoked with no PDF. RetryPDF on revoked is refused too.
func TestRenderPDFVersusRevoke(t *testing.T) {
	env := setupCertTestEnv(t)
	ctx := context.Background()
	block := newBlockingGenerate()
	stubGeneratePDF(t, block.fn)

	_, enrollID := env.completedEnrollment(t)
	certID := env.insertCertificate(t, enrollID, "active", "pending")

	done := make(chan error, 1)
	go func() { done <- env.svc.RenderPDF(ctx, certID) }()
	<-block.entered

	if err := env.svc.Revoke(ctx, env.adminID, certID, "salah peserta", "127.0.0.1", certTestAdminPassword); err != nil {
		t.Fatalf("Revoke during render: %v", err)
	}
	st := env.state(t, certID)
	if st.status != "revoked" || st.claimToken != "" || st.claimedAt != nil || st.nextRetry != nil {
		t.Fatalf("revoke did not clear claim/schedule: %+v", st)
	}

	close(block.release)
	if err := <-done; !errors.Is(err, ErrAlreadyRevoked) {
		t.Fatalf("render after revoke err = %v, want ErrAlreadyRevoked", err)
	}
	st = env.state(t, certID)
	if st.status != "revoked" || st.pdfStatus == "generated" || st.storageKey != "" {
		t.Fatalf("revoked certificate got a PDF: %+v", st)
	}
	if keys := env.store.keys(); len(keys) != 0 {
		t.Fatalf("orphan files after revoke race: %v", keys)
	}
	if err := env.svc.RetryPDF(ctx, env.adminID, certID, "127.0.0.1"); !errors.Is(err, ErrAlreadyRevoked) {
		t.Fatalf("RetryPDF revoked err = %v, want ErrAlreadyRevoked (409)", err)
	}
	if err := env.svc.RenderPDF(ctx, certID); !errors.Is(err, ErrAlreadyRevoked) {
		t.Fatalf("RenderPDF revoked err = %v, want ErrAlreadyRevoked", err)
	}
}

// Lease expiry + fencing: after the lease lapses another renderer takes
// over and succeeds; the original renderer's late finalize must fail on
// the token mismatch and delete its own file, leaving only the winner's.
func TestRenderPDFLeaseExpiryFencing(t *testing.T) {
	env := setupCertTestEnv(t)
	ctx := context.Background()
	block := newBlockingGenerate()
	stubGeneratePDF(t, block.fn)

	_, enrollID := env.completedEnrollment(t)
	certID := env.insertCertificate(t, enrollID, "active", "pending")

	done := make(chan error, 1)
	go func() { done <- env.svc.RenderPDF(ctx, certID) }()
	<-block.entered

	// Simulate the first renderer hanging past its 2-minute lease.
	env.exec(t, `UPDATE certificates SET pdf_claimed_at = NOW() - INTERVAL '3 minutes' WHERE id = $1`, certID)
	if err := env.svc.RenderPDF(ctx, certID); err != nil {
		t.Fatalf("takeover RenderPDF after lease expiry: %v", err)
	}
	winner := env.state(t, certID)
	if winner.pdfStatus != "generated" || winner.storageKey == "" {
		t.Fatalf("takeover state = %+v, want generated", winner)
	}

	close(block.release)
	if err := <-done; !errors.Is(err, ErrPDFAlreadyGenerated) {
		t.Fatalf("stale renderer err = %v, want ErrPDFAlreadyGenerated", err)
	}
	st := env.state(t, certID)
	if st.storageKey != winner.storageKey || st.attempt != 0 || st.claimToken != "" {
		t.Fatalf("stale renderer disturbed winner state: %+v vs winner %+v", st, winner)
	}
	if keys := env.store.keys(); len(keys) != 1 || keys[0] != winner.storageKey {
		t.Fatalf("store keys = %v, want exactly winner [%s]", keys, winner.storageKey)
	}
}

// Consecutive failures back off 1m/5m/15m/60m and stop after 5 attempts
// (next retry NULL, RenderPDF not-due). A manual RetryPDF then resets the
// budget and can succeed; it also ignores a future schedule.
func TestRenderPDFBackoffExhaustionAndManualReset(t *testing.T) {
	env := setupCertTestEnv(t)
	ctx := context.Background()
	fail := true
	calls := 0
	stubGeneratePDF(t, func(d PDFData) ([]byte, error) {
		calls++
		if fail {
			return nil, errors.New("render gagal terus")
		}
		return okPDF(d)
	})

	_, enrollID := env.completedEnrollment(t)
	certID := env.insertCertificate(t, enrollID, "active", "pending")

	wantDelay := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 60 * time.Minute, 0}
	for i, delay := range wantDelay {
		attempt := i + 1
		// Make the scheduled retry due without waiting out the backoff.
		env.exec(t, `UPDATE certificates SET pdf_next_retry_at = NOW() - INTERVAL '1 second'
			WHERE id = $1 AND pdf_next_retry_at IS NOT NULL`, certID)
		before := time.Now()
		if err := env.svc.RenderPDF(ctx, certID); err == nil {
			t.Fatalf("attempt %d: RenderPDF succeeded, want failure", attempt)
		}
		st := env.state(t, certID)
		if st.pdfStatus != "failed" || st.attempt != attempt || st.claimToken != "" {
			t.Fatalf("attempt %d state = %+v, want failed/attempt %d/no claim", attempt, st, attempt)
		}
		if delay == 0 {
			if st.nextRetry != nil {
				t.Fatalf("attempt %d next_retry = %v, want NULL (budget exhausted)", attempt, st.nextRetry)
			}
		} else {
			if st.nextRetry == nil {
				t.Fatalf("attempt %d next_retry NULL, want ~%v", attempt, delay)
			}
			got := st.nextRetry.Sub(before)
			if got < delay-15*time.Second || got > delay+15*time.Second {
				t.Fatalf("attempt %d backoff = %v, want ~%v", attempt, got, delay)
			}
			// Not due yet: an immediate automatic attempt is refused
			// without consuming budget or rendering.
			callsBefore := calls
			if err := env.svc.RenderPDF(ctx, certID); !errors.Is(err, ErrPDFNotDue) {
				t.Fatalf("attempt %d immediate retry err = %v, want ErrPDFNotDue", attempt, err)
			}
			if calls != callsBefore || env.state(t, certID).attempt != attempt {
				t.Fatalf("not-due retry consumed budget/rendered: calls %d->%d", callsBefore, calls)
			}
		}
	}

	// Budget exhausted: automatic path stays closed even if a stale
	// schedule row is made due.
	env.exec(t, `UPDATE certificates SET pdf_next_retry_at = NOW() - INTERVAL '1 second' WHERE id = $1`, certID)
	if err := env.svc.RenderPDF(ctx, certID); !errors.Is(err, ErrPDFNotDue) {
		t.Fatalf("exhausted RenderPDF err = %v, want ErrPDFNotDue", err)
	}

	// Manual retry resets the budget and succeeds.
	fail = false
	if err := env.svc.RetryPDF(ctx, env.adminID, certID, "127.0.0.1"); err != nil {
		t.Fatalf("RetryPDF after exhaustion: %v", err)
	}
	st := env.state(t, certID)
	if st.pdfStatus != "generated" || st.attempt != 0 || st.nextRetry != nil || st.claimToken != "" {
		t.Fatalf("after manual reset state = %+v, want generated/reset", st)
	}

	// Manual retry also ignores a future automatic schedule.
	_, enroll2 := env.completedEnrollment(t)
	cert2 := env.insertCertificate(t, enroll2, "active", "failed")
	env.exec(t, `UPDATE certificates SET pdf_attempt_count = 3,
		pdf_next_retry_at = NOW() + INTERVAL '1 hour' WHERE id = $1`, cert2)
	if err := env.svc.RetryPDF(ctx, env.adminID, cert2, "127.0.0.1"); err != nil {
		t.Fatalf("RetryPDF ignoring schedule: %v", err)
	}
	if st := env.state(t, cert2); st.pdfStatus != "generated" || st.attempt != 0 {
		t.Fatalf("force-retry state = %+v, want generated/attempt reset", st)
	}
}

// Download renders synchronously only when due; an in-progress or not-due
// PDF answers 503 without rendering.
func TestDownloadPDFInProgressAndNotDue(t *testing.T) {
	env := setupCertTestEnv(t)
	calls := 0
	stubGeneratePDF(t, func(d PDFData) ([]byte, error) {
		calls++
		return okPDF(d)
	})
	h := &Handler{svc: env.svc}

	learnerID, enrollID := env.completedEnrollment(t)
	certID := env.insertCertificate(t, enrollID, "active", "pending")
	// Another renderer holds a live lease.
	env.exec(t, `UPDATE certificates SET pdf_claim_token = 'lease-uji',
		pdf_claimed_at = NOW(), pdf_attempt_count = 1 WHERE id = $1`, certID)
	rec := getDownload(t, h, learnerID, certID)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("download in-progress = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("download rendered despite live lease: %d calls", calls)
	}

	// Failed but not due: also 503, no render.
	env.exec(t, `UPDATE certificates SET pdf_status = 'failed', pdf_claim_token = '',
		pdf_claimed_at = NULL, pdf_next_retry_at = NOW() + INTERVAL '1 hour' WHERE id = $1`, certID)
	rec = getDownload(t, h, learnerID, certID)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("download not-due = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("download rendered despite not-due schedule: %d calls", calls)
	}
}

func getDownload(t *testing.T, h *Handler, userID, certID int64) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/certificates/%d/download", certID), nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", fmt.Sprint(certID))
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rctx)
	ctx = web.WithPrincipal(ctx, &web.Principal{
		UserID: userID, Status: "active", Roles: []string{web.RoleLearner},
	})
	rec := httptest.NewRecorder()
	h.download(rec, req.WithContext(ctx))
	return rec
}

// Certificate-number collisions must not block issuance/completion: the
// issuer retries with the next sequence number. The owner can regenerate
// a verification token (shown once); the old link dies immediately and a
// stranger cannot regenerate someone else's.
func TestIssueNumberCollisionAndTokenRegeneration(t *testing.T) {
	env := setupCertTestEnv(t)
	stubGeneratePDF(t, okPDF)
	ctx := context.Background()

	// Block the next sequence number with an unrelated certificate.
	_, blockerEnroll := env.completedEnrollment(t)
	year := time.Now().UTC().Year()
	var lastSeq int
	_ = env.pool.QueryRow(ctx, `SELECT COALESCE((SELECT last_number FROM certificate_sequences WHERE year = $1), 0)`, year).Scan(&lastSeq)
	prefix := loadSettingPool(ctx, env.pool, "certificate_number_prefix", "INP/CERT")
	blockedNumber := FormatCertificateNumber(prefix, year, lastSeq+1)
	env.exec(t, `
		INSERT INTO certificates (enrollment_id, certificate_number, verification_token_hash,
			recipient_name_snapshot, course_title_snapshot, signatory_name_snapshot, signatory_title_snapshot,
			status, pdf_status)
		VALUES ($1, $2, $3, 'Pemblokir', 'Kursus Uji', 'Direktur', 'Direktur', 'active', 'pending')
	`, blockerEnroll, blockedNumber, HashVerificationToken("blocker-token-"+env.prefix))

	learnerID, enrollID := env.completedEnrollment(t)
	res, err := env.svc.IssueManual(ctx, env.adminID, enrollID, "127.0.0.1")
	if err != nil {
		t.Fatalf("IssueManual with colliding next number: %v", err)
	}
	if res.VerificationToken == "" {
		t.Fatal("fresh issuance must return the raw verification token once")
	}
	cert, err := env.svc.GetByID(ctx, res.CertificateID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if cert.CertificateNumber == blockedNumber {
		t.Fatalf("issued number %q collides with blocker", cert.CertificateNumber)
	}
	if _, err := env.svc.GetByVerificationToken(ctx, res.VerificationToken); err != nil {
		t.Fatalf("issued token does not verify: %v", err)
	}

	// Owner regenerates: new token works, old dies.
	newToken, err := env.svc.RegenerateVerificationToken(ctx, learnerID, res.CertificateID, "127.0.0.1")
	if err != nil {
		t.Fatalf("owner regenerate: %v", err)
	}
	if _, err := env.svc.GetByVerificationToken(ctx, newToken); err != nil {
		t.Fatalf("regenerated token does not verify: %v", err)
	}
	if _, err := env.svc.GetByVerificationToken(ctx, res.VerificationToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token after regeneration: err = %v, want ErrNotFound", err)
	}
	// Stranger cannot regenerate.
	strangerID := env.insertUser(t, "stranger")
	if _, err := env.svc.RegenerateVerificationToken(ctx, strangerID, res.CertificateID, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger regenerate: err = %v, want ErrForbidden", err)
	}
	// Number+name verification tolerates extra whitespace/case.
	if _, err := env.svc.GetByNumberAndRecipient(ctx, cert.CertificateNumber, "  pengguna   UJI "); err != nil {
		t.Fatalf("number+name verify with whitespace/case: %v", err)
	}
}
