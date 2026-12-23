package phase6test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/assessment"
	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/certificate"
	"inpartner-lms/internal/course"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/lesson"
	"inpartner-lms/internal/module"
	"inpartner-lms/internal/progress"
	"inpartner-lms/internal/report"
	"inpartner-lms/internal/schedule"
	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/testdb"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type testEnv struct {
	pool      *pgxpool.Pool
	store     *storage.LocalStore
	server    *httptest.Server
	courseSvc *course.Service
	modSvc    *module.Service
	lesSvc    *lesson.Service
	schedSvc  *schedule.Service
	enrollSvc *enrollment.Service
	progSvc   *progress.Service
	assessSvc *assessment.Service
	certSvc   *certificate.Service
	reportSvc *report.Service
	prefix    string
}

var csrfInputRe = regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)

func setupTestEnv(t *testing.T) *testEnv {
	t.Helper()
	// Integration tests only run against an explicit TEST_DATABASE_URL
	// whose database name ends in _test; testdb.URL skips otherwise and
	// never falls back to DATABASE_URL or .env.
	dbURL := testdb.URL(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect database: %v", err)
	}
	store, err := storage.NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	authSvc := auth.NewService(pool, 24*time.Hour)
	courseSvc := course.NewService(pool, store)
	modSvc := module.NewService(pool, store)
	lesSvc := lesson.NewService(pool, store)
	enrollSvc := enrollment.NewService(pool)
	certSvc := certificate.NewService(pool, store, "http://127.0.0.1:8080", jakartaLocation(t))
	progSvc := progress.NewService(pool, certSvc)
	assessSvc := assessment.NewService(pool, progSvc)
	schedSvc := schedule.NewService(pool, jakartaLocation(t), progSvc)
	reportSvc := report.NewService(pool, jakartaLocation(t))

	rateLimiter := web.NewLoginRateLimiter(20, 5*time.Minute)
	authHandler := auth.NewHandler(authSvc, rateLimiter, "inpartner_session", 24*time.Hour, false)
	courseHandler := course.NewHandler(courseSvc, store, enrollSvc)
	moduleHandler := module.NewHandler(modSvc, courseSvc)
	lessonHandler := lesson.NewHandler(lesSvc, courseSvc, modSvc, enrollSvc)
	scheduleHandler := schedule.NewHandler(schedSvc, courseSvc)
	enrollHandler := enrollment.NewHandler(enrollSvc, courseSvc, lesSvc, schedSvc, progSvc, assessSvc)
	progHandler := progress.NewHandler(progSvc)
	assessHandler := assessment.NewHandler(assessSvc, courseSvc, modSvc)
	certHandler := certificate.NewHandler(certSvc, courseSvc)
	reportHandler := report.NewHandler(reportSvc, courseSvc)

	router := web.NewRouter(web.Dependencies{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		IsProduction:      false,
		SessionCookieName: "inpartner_session",
		DB:                pool,
		SessionResolver:   authSvc,
		DashboardStats:    reportSvc,
		RegisterRoutes: func(r chi.Router) {
			authHandler.RegisterRoutes(r)
			courseHandler.RegisterRoutes(r)
			moduleHandler.RegisterRoutes(r)
			lessonHandler.RegisterRoutes(r)
			scheduleHandler.RegisterRoutes(r)
			enrollHandler.RegisterRoutes(r)
			progHandler.RegisterRoutes(r)
			assessHandler.RegisterRoutes(r)
			certHandler.RegisterRoutes(r)
			reportHandler.RegisterRoutes(r)
		},
	})

	srv := httptest.NewServer(router)
	prefix := fmt.Sprintf("p6t_%d_", time.Now().UnixNano())

	env := &testEnv{
		pool:      pool,
		store:     store,
		server:    srv,
		courseSvc: courseSvc,
		modSvc:    modSvc,
		lesSvc:    lesSvc,
		schedSvc:  schedSvc,
		enrollSvc: enrollSvc,
		progSvc:   progSvc,
		assessSvc: assessSvc,
		certSvc:   certSvc,
		reportSvc: reportSvc,
		prefix:    prefix,
	}

	t.Cleanup(func() {
		srv.Close()
		cCtx, cCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cCancel()
		userPat := prefix + "%"
		coursePat := strings.ToUpper(prefix) + "%"

		// audit_logs is append-only (migration 00010): rows stay; actor nullifies via FK on user delete.
		_, _ = pool.Exec(cCtx, `DELETE FROM certificates WHERE enrollment_id IN (SELECT id FROM enrollments WHERE course_id IN (SELECT id FROM courses WHERE code LIKE $1))`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM assessment_answers WHERE attempt_id IN (SELECT aa.id FROM assessment_attempts aa JOIN assessments a ON a.id = aa.assessment_id JOIN courses c ON c.id = a.course_id WHERE c.code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM assessment_attempts WHERE assessment_id IN (SELECT a.id FROM assessments a JOIN courses c ON c.id = a.course_id WHERE c.code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM question_options WHERE question_id IN (SELECT q.id FROM questions q JOIN assessments a ON a.id = q.assessment_id JOIN courses c ON c.id = a.course_id WHERE c.code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM questions WHERE assessment_id IN (SELECT a.id FROM assessments a JOIN courses c ON c.id = a.course_id WHERE c.code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM assessments WHERE course_id IN (SELECT id FROM courses WHERE code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM lesson_progress WHERE enrollment_id IN (SELECT id FROM enrollments WHERE course_id IN (SELECT id FROM courses WHERE code LIKE $1))`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM schedule_attendances WHERE enrollment_id IN (SELECT id FROM enrollments WHERE course_id IN (SELECT id FROM courses WHERE code LIKE $1))`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM enrollments WHERE course_id IN (SELECT id FROM courses WHERE code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM training_schedules WHERE course_id IN (SELECT id FROM courses WHERE code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM lesson_materials WHERE lesson_id IN (SELECT l.id FROM lessons l JOIN course_modules cm ON cm.id = l.module_id JOIN courses c ON c.id = cm.course_id WHERE c.code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM lessons WHERE module_id IN (SELECT cm.id FROM course_modules cm JOIN courses c ON c.id = cm.course_id WHERE c.code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM course_modules WHERE course_id IN (SELECT id FROM courses WHERE code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM course_instructors WHERE course_id IN (SELECT id FROM courses WHERE code LIKE $1)`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM courses WHERE code LIKE $1`, coursePat)
		_, _ = pool.Exec(cCtx, `DELETE FROM sessions WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, userPat)
		_, _ = pool.Exec(cCtx, `DELETE FROM user_roles WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, userPat)
		_, _ = pool.Exec(cCtx, `DELETE FROM users WHERE email LIKE $1`, userPat)
		pool.Close()
	})

	return env
}

func (e *testEnv) createUser(t *testing.T, suffix, fullName, org, category, password string, roles ...string) int64 {
	t.Helper()
	ctx := context.Background()
	hash, err := auth.HashPassword(ctx, password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	email := e.prefix + suffix + "@test.inpartner.local"
	var id int64
	err = e.pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status, organization_name, must_change_password)
		VALUES ($1, $2, $3, $4, 'active', $5, FALSE)
		RETURNING id
	`, email, hash, fullName, category, org).Scan(&id)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if len(roles) > 0 {
		_, err = e.pool.Exec(ctx, `
			INSERT INTO user_roles (user_id, role_id)
			SELECT $1, id FROM roles WHERE code = ANY($2)
		`, id, roles)
		if err != nil {
			t.Fatalf("assign roles: %v", err)
		}
	}
	return id
}

func newClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	return &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func getWithCSRF(t *testing.T, client *http.Client, targetURL string) (string, int, string) {
	t.Helper()
	resp, err := client.Get(targetURL)
	if err != nil {
		t.Fatalf("GET %s: %v", targetURL, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	body := string(b)
	m := csrfInputRe.FindStringSubmatch(body)
	tok := ""
	if len(m) == 2 {
		tok = m[1]
	}
	return tok, resp.StatusCode, body
}

func loginUser(t *testing.T, env *testEnv, suffix, password string) *http.Client {
	t.Helper()
	client := newClient(t)
	csrf, status, _ := getWithCSRF(t, client, env.server.URL+"/login")
	if status != http.StatusOK || csrf == "" {
		t.Fatalf("login GET failed: %d", status)
	}
	resp, err := client.PostForm(env.server.URL+"/login", url.Values{
		"csrf_token": {csrf},
		"email":      {env.prefix + suffix + "@test.inpartner.local"},
		"password":   {password},
	})
	if err != nil {
		t.Fatalf("login POST failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on login for %s, got %d", suffix, resp.StatusCode)
	}
	return client
}

func TestPhase6_CertificateAutoIssuanceIdempotencyAndDownload(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	adminID := env.createUser(t, "adm", "Admin Satu", "INPARTNER", "internal", "Pass12345!", web.RoleLearningAdmin)
	lrnID := env.createUser(t, "lrn1", "Dewi Lestari", "PT Mitra Prima", "external", "Pass12345!", web.RoleLearner)
	_ = env.createUser(t, "lrn2", "Peserta Lain", "PT Lain", "external", "Pass12345!", web.RoleLearner)

	codeBase := strings.ToUpper(env.prefix)
	slugBase := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	courseID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "C1", Slug: slugBase + "c1", Title: "Sertifikasi Manajemen Proyek",
		Status: "published", Audience: "all", EnrollmentMode: "self_enroll",
		RequireMandatoryLessons: true, RequireAssessments: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create course: %v", err)
	}

	modID, err := env.modSvc.Create(ctx, adminID, courseID, "Modul 1", "", 1, true, "127.0.0.1")
	if err != nil {
		t.Fatalf("create module: %v", err)
	}
	lesID, err := env.lesSvc.CreateLesson(ctx, adminID, modID, lesson.SaveLessonInput{
		Title: "Materi Inti", ContentType: "article", BodyMarkdown: "Konten", SortOrder: 1, IsMandatory: true, IsPublished: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create lesson: %v", err)
	}

	assessID, err := env.assessSvc.Create(ctx, adminID, courseID, assessment.SaveAssessmentInput{
		Title: "Ujian Sertifikasi", IsRequired: true, TimeLimitMinutes: 20, MaxAttempts: 2, PassingScore: 70,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create assessment: %v", err)
	}
	qID, err := env.assessSvc.AddQuestion(ctx, adminID, assessID, assessment.SaveQuestionInput{
		QuestionType: "true_false", Prompt: "Benar?", Points: 1, SortOrder: 1,
		Options: []assessment.OptionInput{
			{Text: "Benar", IsCorrect: true},
			{Text: "Salah", IsCorrect: false},
		},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("add question: %v", err)
	}
	if err := env.assessSvc.Update(ctx, adminID, assessID, assessment.SaveAssessmentInput{
		Title: "Ujian Sertifikasi", IsRequired: true, TimeLimitMinutes: 20, MaxAttempts: 2, PassingScore: 70, IsPublished: true,
	}, "127.0.0.1"); err != nil {
		t.Fatalf("publish assessment: %v", err)
	}

	enrollID, err := env.enrollSvc.Enroll(ctx, lrnID, lrnID, courseID, nil, true, "127.0.0.1")
	if err != nil {
		t.Fatalf("enroll learner: %v", err)
	}

	// Complete lesson -> not yet completed (assessment missing)
	if _, justComp, err := env.progSvc.MarkLessonCompleted(ctx, lrnID, courseID, lesID, "127.0.0.1"); err != nil || justComp {
		t.Fatalf("expected lesson complete without course completion yet: justComp=%v err=%v", justComp, err)
	}

	// Pass assessment -> triggers enrollment completion + certificate auto-issuance + PDF rendering
	attID, err := env.assessSvc.StartAttempt(ctx, lrnID, courseID, assessID, "127.0.0.1")
	if err != nil {
		t.Fatalf("start attempt: %v", err)
	}
	var rightOpt int64
	_ = env.pool.QueryRow(ctx, `SELECT id FROM question_options WHERE question_id = $1 AND is_correct = TRUE`, qID).Scan(&rightOpt)
	if _, err := env.assessSvc.SubmitAttempt(ctx, lrnID, attID, map[int64]int64{qID: rightOpt}, "127.0.0.1"); err != nil {
		t.Fatalf("submit attempt: %v", err)
	}

	certs, err := env.certSvc.ListLearnerCertificates(ctx, lrnID)
	if err != nil || len(certs) != 1 {
		t.Fatalf("expected 1 auto-issued certificate, got %d err=%v", len(certs), err)
	}
	cert := certs[0]
	if cert.Status != "active" || cert.PDFStatus != "generated" || cert.RecipientNameSnapshot != "Dewi Lestari" || cert.CourseTitleSnapshot != "Sertifikasi Manajemen Proyek" {
		t.Fatalf("unexpected issued certificate state: %+v", cert)
	}

	// Re-evaluating completion is strictly idempotent and must not create duplicate certificate or advance sequence
	var seqBefore int
	_ = env.pool.QueryRow(ctx, `SELECT last_number FROM certificate_sequences WHERE year = $1`, time.Now().Year()).Scan(&seqBefore)
	if err := database.WithTx(ctx, env.pool, func(tx pgx.Tx) error {
		return env.progSvc.EvaluateCompletionTx(ctx, tx, enrollID, "127.0.0.1")
	}); err != nil {
		t.Fatalf("idempotent re-evaluate completion: %v", err)
	}
	var seqAfter, certCount int
	_ = env.pool.QueryRow(ctx, `SELECT last_number FROM certificate_sequences WHERE year = $1`, time.Now().Year()).Scan(&seqAfter)
	_ = env.pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM certificates WHERE enrollment_id = $1`, enrollID).Scan(&certCount)
	if seqAfter != seqBefore || certCount != 1 {
		t.Fatalf("expected idempotent sequence=%d (got %d) and count=1 (got %d)", seqBefore, seqAfter, certCount)
	}

	// Updating user full_name later does NOT mutate immutable certificate snapshot
	if _, err := env.pool.Exec(ctx, `UPDATE users SET full_name = 'Dewi Baru' WHERE id = $1`, lrnID); err != nil {
		t.Fatalf("update user name: %v", err)
	}
	reloaded, _ := env.certSvc.GetByID(ctx, cert.ID)
	if reloaded.RecipientNameSnapshot != "Dewi Lestari" {
		t.Fatalf("expected immutable snapshot 'Dewi Lestari', got %q", reloaded.RecipientNameSnapshot)
	}

	// Owner learner downloads PDF -> 200 application/pdf; another learner gets 403
	lrn1Client := loginUser(t, env, "lrn1", "Pass12345!")
	dlResp, err := lrn1Client.Get(fmt.Sprintf("%s/certificates/%d/download", env.server.URL, cert.ID))
	if err != nil {
		t.Fatalf("download cert PDF: %v", err)
	}
	pdfBytes, _ := io.ReadAll(dlResp.Body)
	_ = dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK || dlResp.Header.Get("Content-Type") != "application/pdf" || !bytes.HasPrefix(pdfBytes, []byte("%PDF-1.4")) {
		t.Fatalf("unexpected PDF download response: status=%d ct=%s", dlResp.StatusCode, dlResp.Header.Get("Content-Type"))
	}

	lrn2Client := loginUser(t, env, "lrn2", "Pass12345!")
	dlForbidden, err := lrn2Client.Get(fmt.Sprintf("%s/certificates/%d/download", env.server.URL, cert.ID))
	if err != nil {
		t.Fatalf("other learner download: %v", err)
	}
	_ = dlForbidden.Body.Close()
	if dlForbidden.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for other learner downloading certificate, got %d", dlForbidden.StatusCode)
	}
}

func TestPhase6_PublicVerifyRevocationAndPDFRetry(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	adminID := env.createUser(t, "adm2", "Admin Dua", "INPARTNER", "internal", "Pass12345!", web.RoleLearningAdmin)
	lrnID := env.createUser(t, "lrn3", "Ahmad Fauzi", "PT Cahaya", "external", "Pass12345!", web.RoleLearner)

	codeBase := strings.ToUpper(env.prefix)
	slugBase := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	courseID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "C2", Slug: slugBase + "c2", Title: "Kursus Operasional",
		Status: "published", Audience: "all", EnrollmentMode: "self_enroll",
		RequireAttendance: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create course: %v", err)
	}
	enrollID, err := env.enrollSvc.Enroll(ctx, lrnID, lrnID, courseID, nil, true, "127.0.0.1")
	if err != nil {
		t.Fatalf("enroll learner: %v", err)
	}
	// Mark enrollment completed directly & issue manually
	if _, err := env.pool.Exec(ctx, `UPDATE enrollments SET status = 'completed', completed_at = NOW() WHERE id = $1`, enrollID); err != nil {
		t.Fatalf("mark enrollment completed: %v", err)
	}
	issued, err := env.certSvc.IssueManual(ctx, adminID, enrollID, "127.0.0.1")
	if err != nil {
		t.Fatalf("issue manual certificate: %v", err)
	}
	if issued.Outcome != certificate.IssueOutcomeIssued || issued.PDFError != nil {
		t.Fatalf("expected fresh issuance with PDF, got %+v", issued)
	}
	certID := issued.CertificateID
	cert, _ := env.certSvc.GetByID(ctx, certID)

	// Public verification valid
	anonClient := newClient(t)
	csrfAnon, _, _ := getWithCSRF(t, anonClient, env.server.URL+"/verify?number="+url.QueryEscape(cert.CertificateNumber))
	verResp, err := anonClient.PostForm(env.server.URL+"/verify", url.Values{
		"csrf_token": {csrfAnon}, "number": {cert.CertificateNumber}, "recipient_name": {"Ahmad Fauzi"},
	})
	if err != nil {
		t.Fatalf("public verify post: %v", err)
	}
	verBodyBytes, _ := io.ReadAll(verResp.Body)
	_ = verResp.Body.Close()
	verStatus, verBody := verResp.StatusCode, string(verBodyBytes)
	if verStatus != http.StatusOK || !strings.Contains(verBody, "Sertifikat Resmi") || !strings.Contains(verBody, "Ahmad Fauzi") {
		t.Fatalf("expected 200 valid certificate on public verify, got %d", verStatus)
	}

	// Public verification unknown token -> 404
	_, notFoundStatus, notFoundBody := getWithCSRF(t, anonClient, env.server.URL+"/verify/unknown-token-00000000000000000000")
	if notFoundStatus != http.StatusNotFound || !strings.Contains(notFoundBody, "Sertifikat Tidak Ditemukan") {
		t.Fatalf("expected 404 on unknown verify token, got %d", notFoundStatus)
	}

	// Simulate failed PDF then retry via admin handler
	if _, err := env.pool.Exec(ctx, `UPDATE certificates SET pdf_status = 'failed', pdf_storage_key = NULL, pdf_error = 'disk glitch' WHERE id = $1`, certID); err != nil {
		t.Fatalf("simulate pdf failed: %v", err)
	}
	adminClient := loginUser(t, env, "adm2", "Pass12345!")
	csrfAdm, _, _ := getWithCSRF(t, adminClient, env.server.URL+"/admin/certificates")
	retryResp, err := adminClient.PostForm(fmt.Sprintf("%s/admin/certificates/%d/retry-pdf", env.server.URL, certID), url.Values{
		"csrf_token": {csrfAdm},
	})
	if err != nil || retryResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("retry PDF failed: err=%v resp=%v", err, retryResp)
	}
	_ = retryResp.Body.Close()
	afterRetry, _ := env.certSvc.GetByID(ctx, certID)
	if afterRetry.PDFStatus != "generated" || afterRetry.PDFStorageKey == "" {
		t.Fatalf("expected pdf_status='generated' after retry, got %+v", afterRetry)
	}

	// Revoke without reason -> 422; revoke with reason -> 303 & reflected publicly
	badRev, err := adminClient.PostForm(fmt.Sprintf("%s/admin/certificates/%d/revoke", env.server.URL, certID), url.Values{
		"csrf_token":        {csrfAdm},
		"actor_password":    {"Pass12345!"},
		"revocation_reason": {"   "},
	})
	if err != nil {
		t.Fatalf("bad revoke request: %v", err)
	}
	_ = badRev.Body.Close()
	if badRev.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on empty revocation reason, got %d", badRev.StatusCode)
	}

	okRev, err := adminClient.PostForm(fmt.Sprintf("%s/admin/certificates/%d/revoke", env.server.URL, certID), url.Values{
		"csrf_token":        {csrfAdm},
		"actor_password":    {"Pass12345!"},
		"revocation_reason": {"Kesalahan data peserta"},
	})
	if err != nil || okRev.StatusCode != http.StatusSeeOther {
		t.Fatalf("revoke failed: err=%v resp=%v", err, okRev)
	}
	_ = okRev.Body.Close()

	revResp, err := anonClient.PostForm(env.server.URL+"/verify", url.Values{
		"csrf_token": {csrfAnon}, "number": {cert.CertificateNumber}, "recipient_name": {"Ahmad Fauzi"},
	})
	if err != nil {
		t.Fatalf("revoked verify post: %v", err)
	}
	revBodyBytes, _ := io.ReadAll(revResp.Body)
	_ = revResp.Body.Close()
	revVerStatus, revVerBody := revResp.StatusCode, string(revBodyBytes)
	if revVerStatus != http.StatusOK || !strings.Contains(revVerBody, "Sertifikat Ini Telah Dicabut") || !strings.Contains(revVerBody, "Kesalahan data peserta") {
		t.Fatalf("expected public verify to display DICABUT + reason, got %d", revVerStatus)
	}
}

func TestPhase6_ReportsCSVSanitizationAuditAndSettingsRBAC(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	// Snapshot original org_name to restore cleanly on cleanup.
	var origOrgName string
	_ = env.pool.QueryRow(ctx, `SELECT value FROM system_settings WHERE key = 'org_name'`).Scan(&origOrgName)
	t.Cleanup(func() {
		if origOrgName != "" {
			_, _ = env.pool.Exec(context.Background(), `UPDATE system_settings SET value = $1 WHERE key = 'org_name'`, origOrgName)
		}
	})

	superID := env.createUser(t, "sup", "Super Admin", "INPARTNER", "internal", "Pass12345!", web.RoleSuperAdmin)
	lAdminID := env.createUser(t, "ladm", "Learning Admin", "INPARTNER", "internal", "Pass12345!", web.RoleLearningAdmin)
	instYesID := env.createUser(t, "inst_rep", "Instruktur Laporan", "INPARTNER", "internal", "Pass12345!", web.RoleInstructor)
	_ = env.createUser(t, "inst_other", "Instruktur Lain", "INPARTNER", "internal", "Pass12345!", web.RoleInstructor)
	formulaUserID := env.createUser(t, "csvinj", "=CMD|' /C calc'!A0", "@EvilOrg", "external", "Pass12345!", web.RoleLearner)

	codeBase := strings.ToUpper(env.prefix)
	slugBase := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	courseID, err := env.courseSvc.Create(ctx, lAdminID, course.SaveInput{
		Code: codeBase + "R1", Slug: slugBase + "r1", Title: "Kursus Analitik",
		Status: "published", Audience: "all", EnrollmentMode: "self_enroll", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create course: %v", err)
	}
	if err := env.courseSvc.AssignInstructor(ctx, lAdminID, courseID, instYesID, "127.0.0.1", ""); !errors.Is(err, course.ErrValidation) {
		t.Fatalf("expected AssignInstructor without actor password to fail validation, got %v", err)
	}
	if err := env.courseSvc.AssignInstructor(ctx, lAdminID, courseID, instYesID, "127.0.0.1", "Pass12345!"); err != nil {
		t.Fatalf("assign instructor: %v", err)
	}
	if _, err := env.enrollSvc.Enroll(ctx, lAdminID, formulaUserID, courseID, nil, false, "127.0.0.1"); err != nil {
		t.Fatalf("enroll formula user: %v", err)
	}

	lAdminClient := loginUser(t, env, "ladm", "Pass12345!")

	// Learning Admin can view /admin/reports, /admin/audit-logs, and export CSV with formula injection neutralized
	csrfRep, repStatus, repBody := getWithCSRF(t, lAdminClient, env.server.URL+"/admin/reports")
	if repStatus != http.StatusOK || !strings.Contains(repBody, "Ringkasan per Kursus") {
		t.Fatalf("expected 200 on /admin/reports, got %d", repStatus)
	}
	_, audStatus, audBody := getWithCSRF(t, lAdminClient, env.server.URL+"/admin/audit-logs")
	if audStatus != http.StatusOK || !strings.Contains(audBody, "Catatan aktivitas sensitif") {
		t.Fatalf("expected 200 on /admin/audit-logs, got %d", audStatus)
	}

	// Cross-site top-level GET must not trigger sensitive CSV export.
	getCSVResp, err := lAdminClient.Get(fmt.Sprintf("%s/admin/reports/export.csv?course_id=%d", env.server.URL, courseID))
	if err != nil {
		t.Fatalf("get export csv: %v", err)
	}
	_ = getCSVResp.Body.Close()
	if getCSVResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET /admin/reports/export.csv, got %d", getCSVResp.StatusCode)
	}

	csvResp, err := lAdminClient.PostForm(fmt.Sprintf("%s/admin/reports/export.csv?course_id=%d", env.server.URL, courseID), url.Values{
		"csrf_token": {csrfRep},
	})
	if err != nil {
		t.Fatalf("export csv: %v", err)
	}
	csvBytes, _ := io.ReadAll(csvResp.Body)
	_ = csvResp.Body.Close()
	csvText := string(csvBytes)
	if csvResp.StatusCode != http.StatusOK || !strings.Contains(csvResp.Header.Get("Content-Type"), "text/csv") {
		t.Fatalf("unexpected CSV response: %d %s", csvResp.StatusCode, csvResp.Header.Get("Content-Type"))
	}
	if !strings.Contains(csvText, "'=CMD") || !strings.Contains(csvText, "'@EvilOrg") {
		t.Fatalf("expected sanitized formula cells in CSV, got:\n%s", csvText)
	}

	// Learning Admin blocked (403) from /admin/settings
	_, lAdminSetStatus, _ := getWithCSRF(t, lAdminClient, env.server.URL+"/admin/settings")
	if lAdminSetStatus != http.StatusForbidden {
		t.Fatalf("expected 403 for learning_admin on /admin/settings, got %d", lAdminSetStatus)
	}

	// Super Admin updates /admin/settings -> persisted + audited
	superClient := loginUser(t, env, "sup", "Pass12345!")
	csrfSup, setGetStatus, _ := getWithCSRF(t, superClient, env.server.URL+"/admin/settings")
	if setGetStatus != http.StatusOK {
		t.Fatalf("expected 200 for super_admin on /admin/settings, got %d", setGetStatus)
	}
	setPostResp, err := superClient.PostForm(env.server.URL+"/admin/settings", url.Values{
		"csrf_token":     {csrfSup},
		"actor_password": {"Pass12345!"},
		"org_name":       {"PT Inpartner Optima Integra Test"},
	})
	if err != nil || setPostResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("super_admin update settings failed: err=%v resp=%v", err, setPostResp)
	}
	_ = setPostResp.Body.Close()

	var updatedOrg string
	if err := env.pool.QueryRow(ctx, `SELECT value FROM system_settings WHERE key = 'org_name'`).Scan(&updatedOrg); err != nil || updatedOrg != "PT Inpartner Optima Integra Test" {
		t.Fatalf("expected updated org_name persisted, got %q err=%v", updatedOrg, err)
	}

	// Assigned instructor can view course report; unassigned instructor blocked (403)
	instYesClient := loginUser(t, env, "inst_rep", "Pass12345!")
	_, instRepOK, _ := getWithCSRF(t, instYesClient, fmt.Sprintf("%s/instructor/courses/%d/report", env.server.URL, courseID))
	if instRepOK != http.StatusOK {
		t.Fatalf("expected 200 for assigned instructor course report, got %d", instRepOK)
	}

	instNoClient := loginUser(t, env, "inst_other", "Pass12345!")
	_, instRepForbidden, _ := getWithCSRF(t, instNoClient, fmt.Sprintf("%s/instructor/courses/%d/report", env.server.URL, courseID))
	if instRepForbidden != http.StatusForbidden {
		t.Fatalf("expected 403 for unassigned instructor course report, got %d", instRepForbidden)
	}

	_ = superID
}

// jakartaLocation returns the application timezone used by the server under
// test, independent of the host clock timezone.
func jakartaLocation(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("load Asia/Jakarta: %v", err)
	}
	return loc
}
