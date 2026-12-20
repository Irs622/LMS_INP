package phase5test

import (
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
	"inpartner-lms/internal/course"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/lesson"
	"inpartner-lms/internal/module"
	"inpartner-lms/internal/progress"
	"inpartner-lms/internal/schedule"
	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/testdb"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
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
	schedSvc := schedule.NewService(pool, jakartaLocation(t))
	enrollSvc := enrollment.NewService(pool)
	progSvc := progress.NewService(pool)
	assessSvc := assessment.NewService(pool, progSvc)

	schedSvc.SetCompletionEvaluator(progSvc)

	rateLimiter := web.NewLoginRateLimiter(20, 5*time.Minute)
	authHandler := auth.NewHandler(authSvc, rateLimiter, "inpartner_session", 24*time.Hour, false)
	courseHandler := course.NewHandler(courseSvc, store, enrollSvc)
	moduleHandler := module.NewHandler(modSvc, courseSvc)
	lessonHandler := lesson.NewHandler(lesSvc, courseSvc, modSvc, enrollSvc)
	scheduleHandler := schedule.NewHandler(schedSvc, courseSvc)
	enrollHandler := enrollment.NewHandler(enrollSvc, courseSvc, lesSvc, schedSvc)
	enrollHandler.SetProgressReader(progSvc)
	enrollHandler.SetAssessmentReader(assessSvc)
	progHandler := progress.NewHandler(progSvc)
	assessHandler := assessment.NewHandler(assessSvc, courseSvc, modSvc)

	router := web.NewRouter(web.Dependencies{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		IsProduction:      false,
		AppEnv:            "test",
		SessionCookieName: "inpartner_session",
		DB:                pool,
		SessionResolver:   authSvc,
		RegisterRoutes: func(r chi.Router) {
			authHandler.RegisterRoutes(r)
			courseHandler.RegisterRoutes(r)
			moduleHandler.RegisterRoutes(r)
			lessonHandler.RegisterRoutes(r)
			scheduleHandler.RegisterRoutes(r)
			enrollHandler.RegisterRoutes(r)
			progHandler.RegisterRoutes(r)
			assessHandler.RegisterRoutes(r)
		},
	})

	srv := httptest.NewServer(router)
	prefix := fmt.Sprintf("p5t_%d_", time.Now().UnixNano())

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
		prefix:    prefix,
	}

	t.Cleanup(func() {
		srv.Close()
		cCtx, cCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cCancel()
		userPat := prefix + "%"
		coursePat := strings.ToUpper(prefix) + "%"

		_, _ = pool.Exec(cCtx, `
			DELETE FROM audit_logs
			WHERE actor_user_id IN (SELECT id FROM users WHERE email LIKE $1)
			   OR (entity_type = 'course' AND entity_id IN (SELECT id FROM courses WHERE code LIKE $2))
		`, userPat, coursePat)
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

func (e *testEnv) createUser(t *testing.T, suffix, category, password string, roles ...string) int64 {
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
		VALUES ($1, $2, $3, $4, 'active', 'Test Org', FALSE)
		RETURNING id
	`, email, hash, "User "+suffix, category).Scan(&id)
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

func TestPhase5_AssessmentCRUDAndSecurityBoundaries(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	adminID := env.createUser(t, "adm", "internal", "Pass12345!", web.RoleLearningAdmin)
	instYesID := env.createUser(t, "inst_yes", "internal", "Pass12345!", web.RoleInstructor)
	_ = env.createUser(t, "inst_no", "internal", "Pass12345!", web.RoleInstructor)
	lrnID := env.createUser(t, "lrn", "external", "Pass12345!", web.RoleLearner)

	codeBase := strings.ToUpper(env.prefix)
	slugBase := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	courseID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "A1", Slug: slugBase + "a1", Title: "Assessment Security Course",
		Status: "published", Audience: "all", EnrollmentMode: "self_enroll",
		RequireMandatoryLessons: true, RequireAssessments: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create course: %v", err)
	}
	if err := env.courseSvc.AssignInstructor(ctx, adminID, courseID, instYesID, "127.0.0.1"); err != nil {
		t.Fatalf("assign instructor: %v", err)
	}

	// Assigned instructor creates an assessment via service
	assessID, err := env.assessSvc.Create(ctx, instYesID, courseID, assessment.SaveAssessmentInput{
		Title: "Kuis Awal", Description: "Uji pemahaman", IsRequired: true,
		TimeLimitMinutes: 20, MaxAttempts: 2, PassingScore: 70, IsPublished: false,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create assessment: %v", err)
	}

	// Publishing without questions fails
	err = env.assessSvc.Update(ctx, instYesID, assessID, assessment.SaveAssessmentInput{
		Title: "Kuis Awal", IsRequired: true, TimeLimitMinutes: 20, MaxAttempts: 2, PassingScore: 70, IsPublished: true,
	}, "127.0.0.1")
	if !errors.Is(err, assessment.ErrAssessmentNotReady) {
		t.Fatalf("expected ErrAssessmentNotReady when publishing empty assessment, got %v", err)
	}

	// Add single_choice + true_false questions
	if _, err := env.assessSvc.AddQuestion(ctx, instYesID, assessID, assessment.SaveQuestionInput{
		QuestionType: "single_choice", Prompt: "Ibukota Indonesia?", Points: 1, SortOrder: 1,
		Options: []assessment.OptionInput{
			{Text: "Jakarta", IsCorrect: true},
			{Text: "Surabaya", IsCorrect: false},
		},
	}, "127.0.0.1"); err != nil {
		t.Fatalf("add single_choice question: %v", err)
	}
	if _, err := env.assessSvc.AddQuestion(ctx, instYesID, assessID, assessment.SaveQuestionInput{
		QuestionType: "true_false", Prompt: "Go bersifat statically typed.", Points: 1, SortOrder: 2,
		Options: []assessment.OptionInput{
			{Text: "Benar", IsCorrect: true},
			{Text: "Salah", IsCorrect: false},
		},
	}, "127.0.0.1"); err != nil {
		t.Fatalf("add true_false question: %v", err)
	}

	// Publish now succeeds
	if err := env.assessSvc.Update(ctx, instYesID, assessID, assessment.SaveAssessmentInput{
		Title: "Kuis Awal", IsRequired: true, TimeLimitMinutes: 20, MaxAttempts: 2, PassingScore: 70, IsPublished: true,
	}, "127.0.0.1"); err != nil {
		t.Fatalf("publish assessment: %v", err)
	}

	// Unassigned instructor and learner blocked from managing assessment (403)
	instNoClient := loginUser(t, env, "inst_no", "Pass12345!")
	_, instNoStatus, _ := getWithCSRF(t, instNoClient, fmt.Sprintf("%s/manage/courses/%d/assessments", env.server.URL, courseID))
	if instNoStatus != http.StatusForbidden {
		t.Fatalf("expected 403 for unassigned instructor managing assessments, got %d", instNoStatus)
	}

	lrnClient := loginUser(t, env, "lrn", "Pass12345!")
	_, lrnManageStatus, _ := getWithCSRF(t, lrnClient, fmt.Sprintf("%s/manage/courses/%d/assessments", env.server.URL, courseID))
	if lrnManageStatus != http.StatusForbidden {
		t.Fatalf("expected 403 for learner managing assessments, got %d", lrnManageStatus)
	}

	// Unenrolled learner blocked from assessment overview (403)
	_, unenrolledOverview, _ := getWithCSRF(t, lrnClient, fmt.Sprintf("%s/learn/courses/%d/assessments/%d", env.server.URL, courseID, assessID))
	if unenrolledOverview != http.StatusForbidden {
		t.Fatalf("expected 403 for unenrolled learner opening assessment overview, got %d", unenrolledOverview)
	}

	// Enroll learner -> start attempt -> HTML page MUST NOT leak answer key words "(Benar)" or "is_correct"
	if _, err := env.enrollSvc.Enroll(ctx, lrnID, lrnID, courseID, nil, true, "127.0.0.1"); err != nil {
		t.Fatalf("self enroll learner: %v", err)
	}
	attemptID, err := env.assessSvc.StartAttempt(ctx, lrnID, courseID, assessID, "127.0.0.1")
	if err != nil {
		t.Fatalf("start attempt: %v", err)
	}
	_, takeStatus, takeBody := getWithCSRF(t, lrnClient, fmt.Sprintf("%s/learn/attempts/%d", env.server.URL, attemptID))
	if takeStatus != http.StatusOK {
		t.Fatalf("expected 200 taking attempt, got %d", takeStatus)
	}
	if strings.Contains(takeBody, "is_correct") || strings.Contains(takeBody, "(Benar)") {
		t.Fatalf("answer key markers leaked in quiz taking HTML!")
	}
}

func TestPhase5_AttemptLifecycleGradingAndExpiry(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	adminID := env.createUser(t, "adm2", "internal", "Pass12345!", web.RoleLearningAdmin)
	lrn1ID := env.createUser(t, "lrn1", "external", "Pass12345!", web.RoleLearner)
	lrn2ID := env.createUser(t, "lrn2", "external", "Pass12345!", web.RoleLearner)

	codeBase := strings.ToUpper(env.prefix)
	slugBase := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	courseID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "A2", Slug: slugBase + "a2", Title: "Attempt Lifecycle Course",
		Status: "published", Audience: "all", EnrollmentMode: "self_enroll",
		RequireMandatoryLessons: false, RequireAssessments: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create course: %v", err)
	}

	assessID, err := env.assessSvc.Create(ctx, adminID, courseID, assessment.SaveAssessmentInput{
		Title: "Ujian Akhir", IsRequired: true, TimeLimitMinutes: 15, MaxAttempts: 2, PassingScore: 70,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create assessment: %v", err)
	}
	q1ID, err := env.assessSvc.AddQuestion(ctx, adminID, assessID, assessment.SaveQuestionInput{
		QuestionType: "single_choice", Prompt: "2 + 2 = ?", Points: 2, SortOrder: 1,
		Options: []assessment.OptionInput{
			{Text: "4", IsCorrect: true},
			{Text: "5", IsCorrect: false},
		},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("add q1: %v", err)
	}
	q2ID, err := env.assessSvc.AddQuestion(ctx, adminID, assessID, assessment.SaveQuestionInput{
		QuestionType: "true_false", Prompt: "Air mendidih pada 100C.", Points: 2, SortOrder: 2,
		Options: []assessment.OptionInput{
			{Text: "Benar", IsCorrect: true},
			{Text: "Salah", IsCorrect: false},
		},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("add q2: %v", err)
	}
	if err := env.assessSvc.Update(ctx, adminID, assessID, assessment.SaveAssessmentInput{
		Title: "Ujian Akhir", IsRequired: true, TimeLimitMinutes: 15, MaxAttempts: 2, PassingScore: 70, IsPublished: true,
	}, "127.0.0.1"); err != nil {
		t.Fatalf("publish assessment: %v", err)
	}

	if _, err := env.enrollSvc.Enroll(ctx, lrn1ID, lrn1ID, courseID, nil, true, "127.0.0.1"); err != nil {
		t.Fatalf("enroll lrn1: %v", err)
	}
	if _, err := env.enrollSvc.Enroll(ctx, lrn2ID, lrn2ID, courseID, nil, true, "127.0.0.1"); err != nil {
		t.Fatalf("enroll lrn2: %v", err)
	}

	// Start attempt 1 for lrn1 & verify resume returns same attempt ID
	att1, err := env.assessSvc.StartAttempt(ctx, lrn1ID, courseID, assessID, "127.0.0.1")
	if err != nil {
		t.Fatalf("start attempt 1: %v", err)
	}
	att1Resume, err := env.assessSvc.StartAttempt(ctx, lrn1ID, courseID, assessID, "127.0.0.1")
	if err != nil || att1Resume != att1 {
		t.Fatalf("expected resume to return attempt %d, got %d err=%v", att1, att1Resume, err)
	}

	// Anti-IDOR: lrn2 cannot access or submit lrn1's attempt
	lrn2Client := loginUser(t, env, "lrn2", "Pass12345!")
	_, idorGet, _ := getWithCSRF(t, lrn2Client, fmt.Sprintf("%s/learn/attempts/%d", env.server.URL, att1))
	if idorGet != http.StatusForbidden {
		t.Fatalf("expected 403 for lrn2 opening lrn1 attempt, got %d", idorGet)
	}

	// Look up option IDs directly in DB for grading assertions
	var q1Right, q1Wrong, q2Right, q2Wrong int64
	_ = env.pool.QueryRow(ctx, `SELECT id FROM question_options WHERE question_id = $1 AND is_correct = TRUE`, q1ID).Scan(&q1Right)
	_ = env.pool.QueryRow(ctx, `SELECT id FROM question_options WHERE question_id = $1 AND is_correct = FALSE`, q1ID).Scan(&q1Wrong)
	_ = env.pool.QueryRow(ctx, `SELECT id FROM question_options WHERE question_id = $1 AND is_correct = TRUE`, q2ID).Scan(&q2Right)
	_ = env.pool.QueryRow(ctx, `SELECT id FROM question_options WHERE question_id = $1 AND is_correct = FALSE`, q2ID).Scan(&q2Wrong)

	// Submit attempt 1 with 1 right, 1 wrong -> 50% (failed)
	if _, err := env.assessSvc.SubmitAttempt(ctx, lrn1ID, att1, map[int64]int64{q1ID: q1Right, q2ID: q2Wrong}, "127.0.0.1"); err != nil {
		t.Fatalf("submit attempt 1: %v", err)
	}
	res1, err := env.assessSvc.GetAttemptResult(ctx, lrn1ID, att1)
	if err != nil {
		t.Fatalf("get result 1: %v", err)
	}
	if res1.Percentage != 50 || res1.Passed {
		t.Fatalf("expected 50%% failed on attempt 1, got %.2f%% passed=%v", res1.Percentage, res1.Passed)
	}

	// Duplicate submit blocked
	if _, err := env.assessSvc.SubmitAttempt(ctx, lrn1ID, att1, map[int64]int64{q1ID: q1Right, q2ID: q2Right}, "127.0.0.1"); !errors.Is(err, assessment.ErrAttemptClosed) {
		t.Fatalf("expected ErrAttemptClosed on duplicate submit, got %v", err)
	}

	// Force-expire attempt 2 and verify SubmitAttempt commits 'expired' and returns ErrAttemptExpired
	att2, err := env.assessSvc.StartAttempt(ctx, lrn1ID, courseID, assessID, "127.0.0.1")
	if err != nil {
		t.Fatalf("start attempt 2: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE assessment_attempts SET started_at = NOW() - INTERVAL '10 minutes', expires_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, att2); err != nil {
		t.Fatalf("backdate expires_at: %v", err)
	}
	if _, err := env.assessSvc.SubmitAttempt(ctx, lrn1ID, att2, map[int64]int64{q1ID: q1Right, q2ID: q2Right}, "127.0.0.1"); !errors.Is(err, assessment.ErrAttemptExpired) {
		t.Fatalf("expected ErrAttemptExpired on overdue submit, got %v", err)
	}
	var att2Status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM assessment_attempts WHERE id = $1`, att2).Scan(&att2Status); err != nil || att2Status != "expired" {
		t.Fatalf("expected attempt 2 status='expired' committed, got %q err=%v", att2Status, err)
	}

	// Max attempts reached (2/2) -> StartAttempt fails
	if _, err := env.assessSvc.StartAttempt(ctx, lrn1ID, courseID, assessID, "127.0.0.1"); !errors.Is(err, assessment.ErrMaxAttemptsReached) {
		t.Fatalf("expected ErrMaxAttemptsReached, got %v", err)
	}

	// lrn2 submits via HTTP with both right -> 100% passed and course auto-completes!
	attLrn2, err := env.assessSvc.StartAttempt(ctx, lrn2ID, courseID, assessID, "127.0.0.1")
	if err != nil {
		t.Fatalf("start lrn2 attempt: %v", err)
	}
	csrfTake, _, _ := getWithCSRF(t, lrn2Client, fmt.Sprintf("%s/learn/attempts/%d", env.server.URL, attLrn2))
	subResp, err := lrn2Client.PostForm(fmt.Sprintf("%s/learn/attempts/%d/submit", env.server.URL, attLrn2), url.Values{
		"csrf_token":              {csrfTake},
		fmt.Sprintf("q_%d", q1ID): {fmt.Sprintf("%d", q1Right)},
		fmt.Sprintf("q_%d", q2ID): {fmt.Sprintf("%d", q2Right)},
	})
	if err != nil || subResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("HTTP submit failed: err=%v resp=%v", err, subResp)
	}
	_ = subResp.Body.Close()

	var enrollStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM enrollments WHERE user_id = $1 AND course_id = $2`, lrn2ID, courseID).Scan(&enrollStatus); err != nil || enrollStatus != "completed" {
		t.Fatalf("expected lrn2 enrollment to auto-complete after passing required assessment, got %q err=%v", enrollStatus, err)
	}
	_ = q1Wrong
}

func TestPhase5_ProgressAndCompletionPolicyEvaluation(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	adminID := env.createUser(t, "adm3", "internal", "Pass12345!", web.RoleLearningAdmin)
	instID := env.createUser(t, "inst3", "internal", "Pass12345!", web.RoleInstructor)
	lrnID := env.createUser(t, "lrn3", "external", "Pass12345!", web.RoleLearner)

	codeBase := strings.ToUpper(env.prefix)
	slugBase := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	courseID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "P3", Slug: slugBase + "p3", Title: "Full Policy Course",
		Status: "published", Audience: "all", EnrollmentMode: "self_enroll",
		RequireMandatoryLessons: true, RequireAssessments: true,
		MinAssessmentScoreStr: "80", RequireAttendance: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create course: %v", err)
	}
	if err := env.courseSvc.AssignInstructor(ctx, adminID, courseID, instID, "127.0.0.1"); err != nil {
		t.Fatalf("assign instructor: %v", err)
	}

	modID, err := env.modSvc.Create(ctx, adminID, courseID, "Modul Wajib", "", 1, true, "127.0.0.1")
	if err != nil {
		t.Fatalf("create module: %v", err)
	}
	les1ID, err := env.lesSvc.CreateLesson(ctx, adminID, modID, lesson.SaveLessonInput{
		Title: "Pelajaran 1", ContentType: "article", BodyMarkdown: "Isi 1", SortOrder: 1, IsMandatory: true, IsPublished: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create lesson 1: %v", err)
	}
	les2ID, err := env.lesSvc.CreateLesson(ctx, adminID, modID, lesson.SaveLessonInput{
		Title: "Pelajaran 2", ContentType: "article", BodyMarkdown: "Isi 2", SortOrder: 2, IsMandatory: true, IsPublished: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create lesson 2: %v", err)
	}

	schedID, err := env.schedSvc.Create(ctx, adminID, schedule.SaveInput{
		CourseID: courseID, InstructorID: &instID, Title: "Sesi Live", DeliveryMode: "online",
		StartsAtStr: time.Now().In(jakartaLocation(t)).Add(-2 * time.Hour).Format("2006-01-02T15:04"), EndsAtStr: time.Now().In(jakartaLocation(t)).Add(2 * time.Hour).Format("2006-01-02T15:04"), Status: "ongoing",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create schedule: %v", err)
	}

	assessID, err := env.assessSvc.Create(ctx, adminID, courseID, assessment.SaveAssessmentInput{
		Title: "Evaluasi", IsRequired: true, TimeLimitMinutes: 15, MaxAttempts: 3, PassingScore: 70,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create assessment: %v", err)
	}
	qID, err := env.assessSvc.AddQuestion(ctx, adminID, assessID, assessment.SaveQuestionInput{
		QuestionType: "true_false", Prompt: "Test", Points: 1, SortOrder: 1,
		Options: []assessment.OptionInput{
			{Text: "Benar", IsCorrect: true},
			{Text: "Salah", IsCorrect: false},
		},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("add question: %v", err)
	}
	if err := env.assessSvc.Update(ctx, adminID, assessID, assessment.SaveAssessmentInput{
		Title: "Evaluasi", IsRequired: true, TimeLimitMinutes: 15, MaxAttempts: 3, PassingScore: 70, IsPublished: true,
	}, "127.0.0.1"); err != nil {
		t.Fatalf("publish assessment: %v", err)
	}

	enrollID, err := env.enrollSvc.Enroll(ctx, lrnID, lrnID, courseID, &schedID, true, "127.0.0.1")
	if err != nil {
		t.Fatalf("enroll learner: %v", err)
	}

	lrnClient := loginUser(t, env, "lrn3", "Pass12345!")

	// Opening player visits lesson 1 -> lesson_progress = 'in_progress'
	csrfPlayer, learnStatus, _ := getWithCSRF(t, lrnClient, fmt.Sprintf("%s/learn/courses/%d/lessons/%d", env.server.URL, courseID, les1ID))
	if learnStatus != http.StatusOK {
		t.Fatalf("expected 200 opening learning player, got %d", learnStatus)
	}
	var visitStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM lesson_progress WHERE enrollment_id = $1 AND lesson_id = $2`, enrollID, les1ID).Scan(&visitStatus); err != nil || visitStatus != "in_progress" {
		t.Fatalf("expected in_progress after viewing lesson, got %q err=%v", visitStatus, err)
	}

	// Mark both mandatory lessons completed via HTTP
	for _, lid := range []int64{les1ID, les2ID} {
		resp, err := lrnClient.PostForm(fmt.Sprintf("%s/learn/courses/%d/lessons/%d/complete", env.server.URL, courseID, lid), url.Values{"csrf_token": {csrfPlayer}})
		if err != nil || resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("complete lesson %d failed: err=%v resp=%v", lid, err, resp)
		}
		_ = resp.Body.Close()
	}

	// Enrollment still active (missing assessment + attendance)
	snapAfterLessons, err := env.progSvc.GetCourseProgressSnapshot(ctx, enrollID)
	if err != nil {
		t.Fatalf("get snapshot after lessons: %v", err)
	}
	if snapAfterLessons.LessonPercent != 100 || !snapAfterLessons.LessonsMet || snapAfterLessons.IsCompleted {
		t.Fatalf("expected 100%% lessons met but not completed yet, got %+v", snapAfterLessons)
	}

	// Pass assessment (100% >= 80%) -> still active because attendance is required
	attID, err := env.assessSvc.StartAttempt(ctx, lrnID, courseID, assessID, "127.0.0.1")
	if err != nil {
		t.Fatalf("start attempt: %v", err)
	}
	var rightOpt int64
	_ = env.pool.QueryRow(ctx, `SELECT id FROM question_options WHERE question_id = $1 AND is_correct = TRUE`, qID).Scan(&rightOpt)
	if _, err := env.assessSvc.SubmitAttempt(ctx, lrnID, attID, map[int64]int64{qID: rightOpt}, "127.0.0.1"); err != nil {
		t.Fatalf("submit attempt: %v", err)
	}

	snapAfterQuiz, err := env.progSvc.GetCourseProgressSnapshot(ctx, enrollID)
	if err != nil {
		t.Fatalf("get snapshot after quiz: %v", err)
	}
	if !snapAfterQuiz.AssessmentsMet || snapAfterQuiz.AttendanceMet || snapAfterQuiz.IsCompleted {
		t.Fatalf("expected assessments met, attendance not met, not completed yet: %+v", snapAfterQuiz)
	}

	// Assigned instructor marks attendance present -> triggers completion evaluation!
	if err := env.schedSvc.MarkAttendance(ctx, instID, schedID, enrollID, "present", "Hadir penuh", "127.0.0.1"); err != nil {
		t.Fatalf("mark attendance present: %v", err)
	}

	snapFinal, err := env.progSvc.GetCourseProgressSnapshot(ctx, enrollID)
	if err != nil {
		t.Fatalf("get final snapshot: %v", err)
	}
	if !snapFinal.IsCompleted || !snapFinal.AttendanceMet {
		t.Fatalf("expected course to auto-complete after attendance present, got %+v", snapFinal)
	}

	// Verify /my-progress renders 200 with course title
	_, progStatus, progBody := getWithCSRF(t, lrnClient, env.server.URL+"/my-progress")
	if progStatus != http.StatusOK || !strings.Contains(progBody, "Full Policy Course") {
		t.Fatalf("expected /my-progress 200 with course title, got %d", progStatus)
	}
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
