package phase4test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/course"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/lesson"
	"inpartner-lms/internal/module"
	"inpartner-lms/internal/role"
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
	prefix    string
}

var csrfInputRe = regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)

// Minimal 1x1 valid PNG bytes.
var validPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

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

	roleSvc := role.NewService(pool)
	_ = roleSvc
	authSvc := auth.NewService(pool, 24*time.Hour)
	courseSvc := course.NewService(pool, store)
	modSvc := module.NewService(pool, store)
	lesSvc := lesson.NewService(pool, store)
	schedSvc := schedule.NewService(pool, jakartaLocation(t), nil)
	enrollSvc := enrollment.NewService(pool)

	rateLimiter := web.NewLoginRateLimiter(20, 5*time.Minute)
	authHandler := auth.NewHandler(authSvc, rateLimiter, "inpartner_session", 24*time.Hour, false)
	courseHandler := course.NewHandler(courseSvc, store, enrollSvc)
	moduleHandler := module.NewHandler(modSvc, courseSvc)
	lessonHandler := lesson.NewHandler(lesSvc, courseSvc, modSvc, enrollSvc)
	scheduleHandler := schedule.NewHandler(schedSvc, courseSvc)
	enrollHandler := enrollment.NewHandler(enrollSvc, courseSvc, lesSvc, schedSvc, nil, nil)

	router := web.NewRouter(web.Dependencies{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		IsProduction:      false,
		SessionCookieName: "inpartner_session",
		DB:                pool,
		SessionResolver:   authSvc,
		LandingCourses:    courseSvc,
		RegisterRoutes: func(r chi.Router) {
			authHandler.RegisterRoutes(r)
			courseHandler.RegisterRoutes(r)
			moduleHandler.RegisterRoutes(r)
			lessonHandler.RegisterRoutes(r)
			scheduleHandler.RegisterRoutes(r)
			enrollHandler.RegisterRoutes(r)
		},
	})

	srv := httptest.NewServer(router)
	prefix := fmt.Sprintf("p4t_%d_", time.Now().UnixNano())

	env := &testEnv{
		pool:      pool,
		store:     store,
		server:    srv,
		courseSvc: courseSvc,
		modSvc:    modSvc,
		lesSvc:    lesSvc,
		schedSvc:  schedSvc,
		enrollSvc: enrollSvc,
		prefix:    prefix,
	}

	t.Cleanup(func() {
		srv.Close()
		cCtx, cCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cCancel()
		userPat := prefix + "%"
		coursePat := strings.ToUpper(prefix) + "%"

		// audit_logs is append-only (migration 00010): rows stay; actor nullifies via FK on user delete.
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

func postMultipart(t *testing.T, client *http.Client, targetURL, csrf string, fields map[string]string, fileField, fileName string, fileBytes []byte) (int, string, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("csrf_token", csrf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if fileField != "" {
		fw, err := mw.CreateFormFile(fileField, fileName)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		_, _ = fw.Write(fileBytes)
	}
	_ = mw.Close()

	req, err := http.NewRequest(http.MethodPost, targetURL, &buf)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST multipart %s: %v", targetURL, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

func TestPhase4_CatalogVisibilityAndThumbnail(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	adminID := env.createUser(t, "admin_cat", "internal", "Pass12345!", web.RoleLearningAdmin)
	env.createUser(t, "int_user", "internal", "Pass12345!", web.RoleLearner)
	env.createUser(t, "ext_user", "external", "Pass12345!", web.RoleLearner)

	codeBase := strings.ToUpper(env.prefix)
	slugBase := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	draftSlug := slugBase + "draft"
	pubAllSlug := slugBase + "puball"
	pubIntSlug := slugBase + "pubint"

	_, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "DRAFT", Slug: draftSlug, Title: "Draft Course",
		Status: "draft", Audience: "all", EnrollmentMode: "self_enroll", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	pubAllID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "PUBALL", Slug: pubAllSlug, Title: "Public Course",
		Status: "published", Audience: "all", EnrollmentMode: "self_enroll", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create pubAll: %v", err)
	}
	_, err = env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "PUBINT", Slug: pubIntSlug, Title: "Internal Only Course",
		Status: "published", Audience: "internal_only", EnrollmentMode: "self_enroll", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create pubInt: %v", err)
	}

	// Thumbnail upload (fake PNG rejected, valid PNG accepted & served)
	adminClient := loginUser(t, env, "admin_cat", "Pass12345!")
	adminCSRF, _, _ := getWithCSRF(t, adminClient, fmt.Sprintf("%s/admin/courses/%d/edit", env.server.URL, pubAllID))
	badThumbStatus, _, _ := postMultipart(t, adminClient, fmt.Sprintf("%s/admin/courses/%d", env.server.URL, pubAllID), adminCSRF, map[string]string{
		"code": codeBase + "PUBALL", "slug": pubAllSlug, "title": "Public Course",
		"status": "published", "audience": "all", "enrollment_mode": "self_enroll", "require_mandatory_lessons": "on",
	}, "thumbnail", "bad.png", []byte("not-a-png"))
	if badThumbStatus != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for fake PNG thumbnail, got %d", badThumbStatus)
	}

	okThumbStatus, _, _ := postMultipart(t, adminClient, fmt.Sprintf("%s/admin/courses/%d", env.server.URL, pubAllID), adminCSRF, map[string]string{
		"code": codeBase + "PUBALL", "slug": pubAllSlug, "title": "Public Course",
		"status": "published", "audience": "all", "enrollment_mode": "self_enroll", "require_mandatory_lessons": "on",
	}, "thumbnail", "cover.png", validPNG)
	if okThumbStatus != http.StatusSeeOther {
		t.Fatalf("expected 303 for valid PNG thumbnail, got %d", okThumbStatus)
	}

	anonClient := newClient(t)
	_, stDraft, _ := getWithCSRF(t, anonClient, env.server.URL+"/courses/"+draftSlug)
	if stDraft != http.StatusNotFound {
		t.Fatalf("expected draft course -> 404, got %d", stDraft)
	}
	_, stPubAll, _ := getWithCSRF(t, anonClient, env.server.URL+"/courses/"+pubAllSlug)
	if stPubAll != http.StatusOK {
		t.Fatalf("expected public course -> 200, got %d", stPubAll)
	}
	_, stPubIntAnon, _ := getWithCSRF(t, anonClient, env.server.URL+"/courses/"+pubIntSlug)
	// Forbidden internal_only slugs answer 404 (same as unknown slug) so
	// anonymous visitors cannot probe which slugs exist.
	if stPubIntAnon != http.StatusNotFound {
		t.Fatalf("expected internal_only course for anon -> 404, got %d", stPubIntAnon)
	}

	// Serve thumbnail check
	thumbResp, err := anonClient.Get(fmt.Sprintf("%s/courses/%d/thumbnail", env.server.URL, pubAllID))
	if err != nil {
		t.Fatalf("GET thumbnail: %v", err)
	}
	_ = thumbResp.Body.Close()
	// Uploads are normalized to JPEG (EXIF stripped/oriented).
	if thumbResp.StatusCode != http.StatusOK || thumbResp.Header.Get("Content-Type") != "image/jpeg" || thumbResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected thumbnail response: code=%d ct=%s nosniff=%s", thumbResp.StatusCode, thumbResp.Header.Get("Content-Type"), thumbResp.Header.Get("X-Content-Type-Options"))
	}

	extClient := loginUser(t, env, "ext_user", "Pass12345!")
	_, stPubIntExt, _ := getWithCSRF(t, extClient, env.server.URL+"/courses/"+pubIntSlug)
	// External users get the same 404 as anonymous: internal_only
	// slugs must be indistinguishable from nonexistent ones.
	if stPubIntExt != http.StatusNotFound {
		t.Fatalf("expected internal_only course for external user -> 404, got %d", stPubIntExt)
	}

	intClient := loginUser(t, env, "int_user", "Pass12345!")
	_, stPubIntUser, _ := getWithCSRF(t, intClient, env.server.URL+"/courses/"+pubIntSlug)
	if stPubIntUser != http.StatusOK {
		t.Fatalf("expected internal_only course for internal user -> 200, got %d", stPubIntUser)
	}
}

func TestPhase4_InstructorAssignmentAndMaterialSecurity(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	adminID := env.createUser(t, "admin_inst", "internal", "Pass12345!", web.RoleLearningAdmin)
	instAssignedID := env.createUser(t, "inst_yes", "internal", "Pass12345!", web.RoleInstructor)
	env.createUser(t, "inst_no", "internal", "Pass12345!", web.RoleInstructor)
	learnerEnrolledID := env.createUser(t, "lrn_yes", "external", "Pass12345!", web.RoleLearner)
	env.createUser(t, "lrn_no", "external", "Pass12345!", web.RoleLearner)

	codeBase := strings.ToUpper(env.prefix)
	slugBase := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	courseID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "INST", Slug: slugBase + "inst", Title: "Instructor Course",
		Status: "published", Audience: "all", EnrollmentMode: "admin_only", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create course: %v", err)
	}
	if err := env.courseSvc.AssignInstructor(ctx, adminID, courseID, instAssignedID, "127.0.0.1", "Pass12345!"); err != nil {
		t.Fatalf("assign instructor: %v", err)
	}
	schedID, err := env.schedSvc.Create(ctx, adminID, schedule.SaveInput{
		CourseID: courseID, InstructorID: &instAssignedID, Title: "Sesi Live 1",
		DeliveryMode: "online", StartsAtStr: time.Now().In(jakartaLocation(t)).Add(-2 * time.Hour).Format("2006-01-02T15:04"), EndsAtStr: time.Now().In(jakartaLocation(t)).Add(2 * time.Hour).Format("2006-01-02T15:04"), Status: "ongoing",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create schedule: %v", err)
	}
	enrollID, err := env.enrollSvc.Enroll(ctx, adminID, learnerEnrolledID, courseID, &schedID, false, "127.0.0.1")
	if err != nil {
		t.Fatalf("enroll learner: %v", err)
	}

	instYesClient := loginUser(t, env, "inst_yes", "Pass12345!")
	instNoClient := loginUser(t, env, "inst_no", "Pass12345!")

	// Unassigned instructor blocked from curriculum & participants & attendance
	for _, path := range []string{
		fmt.Sprintf("/manage/courses/%d/curriculum", courseID),
		fmt.Sprintf("/instructor/courses/%d/participants", courseID),
		fmt.Sprintf("/manage/schedules/%d/attendance", schedID),
	} {
		_, st, _ := getWithCSRF(t, instNoClient, env.server.URL+path)
		if st != http.StatusForbidden {
			t.Fatalf("expected unassigned instructor on %s -> 403, got %d", path, st)
		}
	}

	// Assigned instructor creates module -> lesson -> uploads material
	csrf, stCur, _ := getWithCSRF(t, instYesClient, fmt.Sprintf("%s/manage/courses/%d/curriculum", env.server.URL, courseID))
	if stCur != http.StatusOK {
		t.Fatalf("assigned instructor curriculum expected 200, got %d", stCur)
	}
	modResp, err := instYesClient.PostForm(fmt.Sprintf("%s/manage/courses/%d/modules", env.server.URL, courseID), url.Values{
		"csrf_token": {csrf}, "title": {"Modul 1"}, "sort_order": {"1"}, "is_published": {"on"},
	})
	if err != nil || modResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create module failed: err=%v status=%v", err, modResp)
	}
	_ = modResp.Body.Close()

	mods, _ := env.modSvc.ListByCourse(ctx, courseID, false)
	if len(mods) != 1 {
		t.Fatalf("expected 1 module, got %d", len(mods))
	}

	csrfLes, _, _ := getWithCSRF(t, instYesClient, fmt.Sprintf("%s/manage/modules/%d/lessons/new", env.server.URL, mods[0].ID))
	lesResp, err := instYesClient.PostForm(fmt.Sprintf("%s/manage/modules/%d/lessons", env.server.URL, mods[0].ID), url.Values{
		"csrf_token": {csrfLes}, "title": {"Materi PDF"}, "content_type": {"document"},
		"body_markdown": {"Silakan unduh panduan."}, "sort_order": {"1"}, "is_mandatory": {"on"}, "is_published": {"on"},
	})
	if err != nil || lesResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create lesson failed: err=%v status=%v", err, lesResp)
	}
	_ = lesResp.Body.Close()

	curr, _ := env.lesSvc.ListCurriculum(ctx, courseID, false)
	lessonID := curr[0].Lessons[0].ID

	// Disallowed / spoofed upload rejected
	csrfUpload, _, _ := getWithCSRF(t, instYesClient, fmt.Sprintf("%s/manage/lessons/%d/edit", env.server.URL, lessonID))
	stBadExt, _, _ := postMultipart(t, instYesClient, fmt.Sprintf("%s/manage/lessons/%d/materials", env.server.URL, lessonID), csrfUpload, map[string]string{
		"title": "Script",
	}, "file", "evil.sh", []byte("#!/bin/sh\nwhoami\n"))
	if stBadExt != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for .sh upload, got %d", stBadExt)
	}

	stSpoofPDF, _, _ := postMultipart(t, instYesClient, fmt.Sprintf("%s/manage/lessons/%d/materials", env.server.URL, lessonID), csrfUpload, map[string]string{
		"title": "Fake PDF",
	}, "file", "fake.pdf", []byte("<html><script>alert(1)</script></html>"))
	if stSpoofPDF != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for HTML spoofed as PDF, got %d", stSpoofPDF)
	}

	// Valid PDF uploaded
	stGoodPDF, _, _ := postMultipart(t, instYesClient, fmt.Sprintf("%s/manage/lessons/%d/materials", env.server.URL, lessonID), csrfUpload, map[string]string{
		"title": "Panduan Resmi",
	}, "file", "panduan.pdf", []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n"))
	if stGoodPDF != http.StatusSeeOther {
		t.Fatalf("expected 303 for valid PDF upload, got %d", stGoodPDF)
	}

	lesUpdated, _ := env.lesSvc.GetLesson(ctx, lessonID)
	if len(lesUpdated.Materials) != 1 {
		t.Fatalf("expected 1 material attached, got %d", len(lesUpdated.Materials))
	}
	matID := lesUpdated.Materials[0].ID

	// Enrolled learner can preview inline immediately; download is gated
	// until mandatory course materials are completed; unenrolled gets 403.
	lrnYesClient := loginUser(t, env, "lrn_yes", "Pass12345!")
	lrnNoClient := loginUser(t, env, "lrn_no", "Pass12345!")

	viewYes, err := lrnYesClient.Get(fmt.Sprintf("%s/materials/%d/view", env.server.URL, matID))
	if err != nil {
		t.Fatalf("enrolled learner view: %v", err)
	}
	viewBytes, _ := io.ReadAll(viewYes.Body)
	_ = viewYes.Body.Close()
	if viewYes.StatusCode != http.StatusOK || !strings.Contains(viewYes.Header.Get("Content-Disposition"), "inline") || viewYes.Header.Get("X-Content-Type-Options") != "nosniff" || !bytes.HasPrefix(viewBytes, []byte("%PDF-1.4")) {
		t.Fatalf("unexpected enrolled view response: code=%d cd=%s", viewYes.StatusCode, viewYes.Header.Get("Content-Disposition"))
	}

	viewNo, err := lrnNoClient.Get(fmt.Sprintf("%s/materials/%d/view", env.server.URL, matID))
	if err != nil {
		t.Fatalf("unenrolled learner view: %v", err)
	}
	_ = viewNo.Body.Close()
	if viewNo.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unenrolled learner viewing material, got %d", viewNo.StatusCode)
	}

	dlLocked, err := lrnYesClient.Get(fmt.Sprintf("%s/materials/%d/download", env.server.URL, matID))
	if err != nil {
		t.Fatalf("enrolled learner gated download: %v", err)
	}
	_ = dlLocked.Body.Close()
	if dlLocked.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for enrolled learner downloading before completion, got %d", dlLocked.StatusCode)
	}

	if _, err := env.pool.Exec(ctx, `
		INSERT INTO lesson_progress (enrollment_id, lesson_id, course_id, status, completed_at, updated_at)
		VALUES ($1, $2, $3, 'completed', NOW(), NOW())
		ON CONFLICT (enrollment_id, lesson_id)
		DO UPDATE SET status = 'completed', completed_at = NOW(), updated_at = NOW()
	`, enrollID, lessonID, courseID); err != nil {
		t.Fatalf("mark lesson completed for download unlock: %v", err)
	}

	dlYes, err := lrnYesClient.Get(fmt.Sprintf("%s/materials/%d/download", env.server.URL, matID))
	if err != nil {
		t.Fatalf("enrolled learner download: %v", err)
	}
	dlBytes, _ := io.ReadAll(dlYes.Body)
	_ = dlYes.Body.Close()
	if dlYes.StatusCode != http.StatusOK || !strings.Contains(dlYes.Header.Get("Content-Disposition"), "attachment") || dlYes.Header.Get("X-Content-Type-Options") != "nosniff" || !bytes.HasPrefix(dlBytes, []byte("%PDF-1.4")) {
		t.Fatalf("unexpected enrolled download response: code=%d cd=%s", dlYes.StatusCode, dlYes.Header.Get("Content-Disposition"))
	}

	dlNo, err := lrnNoClient.Get(fmt.Sprintf("%s/materials/%d/download", env.server.URL, matID))
	if err != nil {
		t.Fatalf("unenrolled learner download: %v", err)
	}
	_ = dlNo.Body.Close()
	if dlNo.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unenrolled learner downloading material, got %d", dlNo.StatusCode)
	}

	// Assigned instructor marks attendance -> persisted; unassigned instructor blocked
	csrfAtt, _, _ := getWithCSRF(t, instYesClient, fmt.Sprintf("%s/manage/schedules/%d/attendance", env.server.URL, schedID))
	attResp, err := instYesClient.PostForm(fmt.Sprintf("%s/manage/schedules/%d/attendance", env.server.URL, schedID), url.Values{
		"csrf_token":    {csrfAtt},
		"enrollment_id": {fmt.Sprintf("%d", enrollID)},
		"status":        {"present"},
		"notes":         {"Hadir tepat waktu"},
	})
	if err != nil || attResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("mark attendance failed: err=%v resp=%v", err, attResp)
	}
	_ = attResp.Body.Close()

	var attStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM schedule_attendances WHERE schedule_id = $1 AND enrollment_id = $2`, schedID, enrollID).Scan(&attStatus); err != nil || attStatus != "present" {
		t.Fatalf("expected attendance persisted as present, got %q err=%v", attStatus, err)
	}

	// Unassigned instructor POST attendance -> 403
	csrfInstNo, _, _ := getWithCSRF(t, instNoClient, env.server.URL+"/instructor/courses")
	unauthAtt, err := instNoClient.PostForm(fmt.Sprintf("%s/manage/schedules/%d/attendance", env.server.URL, schedID), url.Values{
		"csrf_token": {csrfInstNo}, "enrollment_id": {fmt.Sprintf("%d", enrollID)}, "status": {"absent"},
	})
	if err != nil {
		t.Fatalf("unauth attendance req: %v", err)
	}
	_ = unauthAtt.Body.Close()
	if unauthAtt.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unassigned instructor marking attendance, got %d", unauthAtt.StatusCode)
	}
}

func TestPhase4_EnrollmentBusinessRulesAndPlayerAccess(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	adminID := env.createUser(t, "admin_enr", "internal", "Pass12345!", web.RoleLearningAdmin)
	lrn1ID := env.createUser(t, "lrn1", "external", "Pass12345!", web.RoleLearner)
	lrn2ID := env.createUser(t, "lrn2", "external", "Pass12345!", web.RoleLearner)

	codeBase := strings.ToUpper(env.prefix)
	slugBase := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	draftID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "EDRAFT", Slug: slugBase + "edraft", Title: "Draft Enroll",
		Status: "draft", Audience: "all", EnrollmentMode: "self_enroll", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	intOnlyID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "EINT", Slug: slugBase + "eint", Title: "Internal Enroll",
		Status: "published", Audience: "internal_only", EnrollmentMode: "self_enroll", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create intOnly: %v", err)
	}
	adminOnlyID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "EADM", Slug: slugBase + "eadm", Title: "Admin Only Enroll",
		Status: "published", Audience: "all", EnrollmentMode: "admin_only", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create adminOnly: %v", err)
	}
	selfEnrollID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code: codeBase + "ESELF", Slug: slugBase + "eself", Title: "Self Enroll Cap 1",
		Status: "published", Audience: "all", EnrollmentMode: "self_enroll", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create selfEnroll: %v", err)
	}

	// Schedule with capacity = 1
	capOneSchedID, err := env.schedSvc.Create(ctx, adminID, schedule.SaveInput{
		CourseID: selfEnrollID, Title: "Batch Terbatas", DeliveryMode: "onsite",
		StartsAtStr: "2027-02-01T09:00", EndsAtStr: "2027-02-01T16:00", CapacityStr: "1", Status: "scheduled",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create cap=1 schedule: %v", err)
	}

	// 1. Enrollment into unpublished/draft course fails
	if _, err := env.enrollSvc.Enroll(ctx, adminID, lrn1ID, draftID, nil, false, "127.0.0.1"); err != enrollment.ErrCourseNotPublished {
		t.Fatalf("expected ErrCourseNotPublished, got %v", err)
	}

	// 2. External user enrolling into internal_only course fails
	lrn1Client := loginUser(t, env, "lrn1", "Pass12345!")
	csrf1, _, _ := getWithCSRF(t, lrn1Client, env.server.URL+"/courses")
	respInt, err := lrn1Client.PostForm(fmt.Sprintf("%s/courses/%d/enroll", env.server.URL, intOnlyID), url.Values{"csrf_token": {csrf1}})
	if err != nil {
		t.Fatalf("self enroll internal_only: %v", err)
	}
	_ = respInt.Body.Close()
	if respInt.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for external user enrolling internal_only, got %d", respInt.StatusCode)
	}

	// 3. Self-enrolling into admin_only course fails (403)
	respAdm, err := lrn1Client.PostForm(fmt.Sprintf("%s/courses/%d/enroll", env.server.URL, adminOnlyID), url.Values{"csrf_token": {csrf1}})
	if err != nil {
		t.Fatalf("self enroll admin_only: %v", err)
	}
	_ = respAdm.Body.Close()
	if respAdm.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for self-enroll on admin_only course, got %d", respAdm.StatusCode)
	}

	// 4. Learner 1 cannot access learning player before enrollment (403)
	_, preLearnStatus, _ := getWithCSRF(t, lrn1Client, fmt.Sprintf("%s/learn/courses/%d", env.server.URL, selfEnrollID))
	if preLearnStatus != http.StatusForbidden {
		t.Fatalf("expected 403 accessing course without enrollment, got %d", preLearnStatus)
	}

	// 5. Valid self-enrollment with schedule capacity=1 succeeds
	respOk, err := lrn1Client.PostForm(fmt.Sprintf("%s/courses/%d/enroll", env.server.URL, selfEnrollID), url.Values{
		"csrf_token":  {csrf1},
		"schedule_id": {fmt.Sprintf("%d", capOneSchedID)},
	})
	if err != nil || respOk.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on valid self-enroll, got err=%v resp=%v", err, respOk)
	}
	_ = respOk.Body.Close()

	// 6. Duplicate enrollment rejected (409)
	if _, err := env.enrollSvc.Enroll(ctx, adminID, lrn1ID, selfEnrollID, nil, false, "127.0.0.1"); err != enrollment.ErrAlreadyEnrolled {
		t.Fatalf("expected ErrAlreadyEnrolled, got %v", err)
	}

	// 7. Learner 2 exceeds capacity=1 on capOneSchedID -> ErrScheduleFull
	if _, err := env.enrollSvc.Enroll(ctx, lrn2ID, lrn2ID, selfEnrollID, &capOneSchedID, true, "127.0.0.1"); err != enrollment.ErrScheduleFull {
		t.Fatalf("expected ErrScheduleFull, got %v", err)
	}

	// 8. Enrolled Learner 1 can access /my-courses and /learn/courses/{id}
	_, myStatus, myBody := getWithCSRF(t, lrn1Client, env.server.URL+"/my-courses")
	if myStatus != http.StatusOK || !strings.Contains(myBody, "Self Enroll Cap 1") {
		t.Fatalf("expected /my-courses 200 with course title, got %d", myStatus)
	}
	_, learnStatus, learnBody := getWithCSRF(t, lrn1Client, fmt.Sprintf("%s/learn/courses/%d", env.server.URL, selfEnrollID))
	if learnStatus != http.StatusOK || !strings.Contains(learnBody, "Self Enroll Cap 1") {
		t.Fatalf("expected /learn/courses/%d 200, got %d", selfEnrollID, learnStatus)
	}

	// 9. Assigned instructor without learner role cannot enroll into their assigned course (ADR-009)
	instOnlyID := env.createUser(t, "inst_conflict", "internal", "Pass12345!", web.RoleInstructor)
	if err := env.courseSvc.AssignInstructor(ctx, adminID, selfEnrollID, instOnlyID, "127.0.0.1", "Pass12345!"); err != nil {
		t.Fatalf("assign instructor for conflict test: %v", err)
	}
	if _, err := env.enrollSvc.Enroll(ctx, instOnlyID, instOnlyID, selfEnrollID, nil, true, "127.0.0.1"); !errors.Is(err, enrollment.ErrInstructorConflict) {
		t.Fatalf("expected ErrInstructorConflict for assigned instructor without learner role, got %v", err)
	}
	instConflictClient := loginUser(t, env, "inst_conflict", "Pass12345!")
	csrfInst, _, _ := getWithCSRF(t, instConflictClient, env.server.URL+"/courses")
	respConflict, err := instConflictClient.PostForm(fmt.Sprintf("%s/courses/%d/enroll", env.server.URL, selfEnrollID), url.Values{"csrf_token": {csrfInst}})
	if err != nil {
		t.Fatalf("self enroll conflict HTTP: %v", err)
	}
	_ = respConflict.Body.Close()
	if respConflict.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for assigned instructor self-enroll without learner role, got %d", respConflict.StatusCode)
	}

	// 10. Schedule creation with non-instructor user fails validation
	if _, err := env.schedSvc.Create(ctx, adminID, schedule.SaveInput{
		CourseID:     selfEnrollID,
		InstructorID: &lrn1ID,
		Title:        "Jadwal Instruktur Tidak Valid",
		DeliveryMode: "online",
		StartsAtStr:  "2027-03-01T09:00",
		EndsAtStr:    "2027-03-01T11:00",
		Status:       "scheduled",
	}, "127.0.0.1"); !errors.Is(err, schedule.ErrValidation) {
		t.Fatalf("expected schedule.ErrValidation for non-instructor instructor_id, got %v", err)
	}

	// 11. Deleting a module removes attached physical material files from disk
	delModID, err := env.modSvc.Create(ctx, adminID, selfEnrollID, "Modul Hapus File", "", 9, true, "127.0.0.1")
	if err != nil {
		t.Fatalf("create module for delete test: %v", err)
	}
	delLesID, err := env.lesSvc.CreateLesson(ctx, adminID, delModID, lesson.SaveLessonInput{
		Title: "Pelajaran Lampiran", ContentType: "document", SortOrder: 1, IsPublished: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create lesson for delete test: %v", err)
	}
	if _, err := env.lesSvc.UploadMaterial(ctx, adminID, delLesID, "Dokumen Hapus", "hapus.pdf", []byte("%PDF-1.4\n%%EOF\n"), "127.0.0.1"); err != nil {
		t.Fatalf("upload material for delete test: %v", err)
	}
	lesBeforeDel, err := env.lesSvc.GetLesson(ctx, delLesID)
	if err != nil || len(lesBeforeDel.Materials) != 1 {
		t.Fatalf("expected 1 material before module delete, got %d err=%v", len(lesBeforeDel.Materials), err)
	}
	storageKey := lesBeforeDel.Materials[0].StorageKey
	if _, err := env.modSvc.Delete(ctx, adminID, delModID, "127.0.0.1"); err != nil {
		t.Fatalf("delete module: %v", err)
	}
	if _, openErr := env.lesSvc.OpenMaterial(storageKey); openErr == nil {
		t.Fatalf("expected physical material file %q to be deleted after module delete", storageKey)
	}
}

func TestLandingPage_LiveCoursesAndAudienceIsolation(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	adminID := env.createUser(t, "land_admin", "internal", "Pass12345!", web.RoleLearningAdmin)
	_ = env.createUser(t, "land_ext", "external", "Pass12345!", web.RoleLearner)
	_ = env.createUser(t, "land_int", "internal", "Pass12345!", web.RoleLearner)

	slugPrefix := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	pubCode := strings.ToUpper(env.prefix) + "LPUB"
	pubSlug := slugPrefix + "lpub"
	pubTitle := "Landing Publik " + env.prefix
	pubID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code:           pubCode,
		Slug:           pubSlug,
		Title:          pubTitle,
		Summary:        "Kursus publik terstruktur untuk uji landing page.",
		Status:         "published",
		Audience:       "all",
		EnrollmentMode: "self_enroll", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create public course: %v", err)
	}

	modID, err := env.modSvc.Create(ctx, adminID, pubID, "Modul Landing", "", 1, true, "127.0.0.1")
	if err != nil {
		t.Fatalf("create module: %v", err)
	}
	if _, err := env.lesSvc.CreateLesson(ctx, adminID, modID, lesson.SaveLessonInput{
		Title: "Pelajaran Landing", ContentType: "article", BodyMarkdown: "Konten", SortOrder: 1, IsPublished: true,
	}, "127.0.0.1"); err != nil {
		t.Fatalf("create lesson: %v", err)
	}
	if _, err := env.schedSvc.Create(ctx, adminID, schedule.SaveInput{
		CourseID:     pubID,
		Title:        "Batch Landing",
		DeliveryMode: "online",
		StartsAtStr:  "2027-06-01T09:00",
		EndsAtStr:    "2027-06-01T12:00",
		CapacityStr:  "15",
		Status:       "scheduled",
	}, "127.0.0.1"); err != nil {
		t.Fatalf("create schedule: %v", err)
	}

	intCode := strings.ToUpper(env.prefix) + "LINT"
	intSlug := slugPrefix + "lint"
	intTitle := "Landing Internal Rahasia " + env.prefix
	if _, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code:           intCode,
		Slug:           intSlug,
		Title:          intTitle,
		Summary:        "Kursus internal yang tidak boleh tampil ke publik.",
		Status:         "published",
		Audience:       "internal_only",
		EnrollmentMode: "admin_only", RequireMandatoryLessons: true,
	}, "127.0.0.1"); err != nil {
		t.Fatalf("create internal course: %v", err)
	}

	// 1. Guest sees public course and its live metadata, never internal_only course.
	guestClient := newClient(t)
	_, stGuest, bodyGuest := getWithCSRF(t, guestClient, env.server.URL+"/")
	if stGuest != http.StatusOK {
		t.Fatalf("guest GET /: expected 200, got %d", stGuest)
	}
	if !strings.Contains(bodyGuest, pubTitle) || !strings.Contains(bodyGuest, "/courses/"+pubSlug) {
		t.Fatalf("expected guest landing to contain public course %q and /courses/%s", pubTitle, pubSlug)
	}
	if !strings.Contains(bodyGuest, "15 kursi tersisa") {
		t.Fatalf("expected guest landing to show remaining seats for public schedule")
	}
	if strings.Contains(bodyGuest, intTitle) || strings.Contains(bodyGuest, "/courses/"+intSlug) {
		t.Fatalf("guest landing leaked internal_only course %q", intTitle)
	}

	// 2. External learner sees public course, never internal_only course.
	extClient := loginUser(t, env, "land_ext", "Pass12345!")
	_, stExt, bodyExt := getWithCSRF(t, extClient, env.server.URL+"/")
	if stExt != http.StatusOK {
		t.Fatalf("external GET /: expected 200, got %d", stExt)
	}
	if !strings.Contains(bodyExt, pubTitle) {
		t.Fatalf("expected external landing to contain public course %q", pubTitle)
	}
	if strings.Contains(bodyExt, intTitle) {
		t.Fatalf("external landing leaked internal_only course %q", intTitle)
	}

	// 3. Internal user sees both public and internal_only courses.
	intClient := loginUser(t, env, "land_int", "Pass12345!")
	_, stInt, bodyInt := getWithCSRF(t, intClient, env.server.URL+"/")
	if stInt != http.StatusOK {
		t.Fatalf("internal GET /: expected 200, got %d", stInt)
	}
	if !strings.Contains(bodyInt, pubTitle) || !strings.Contains(bodyInt, intTitle) {
		t.Fatalf("expected internal landing to include both %q and %q", pubTitle, intTitle)
	}
}

func TestCatalogPage_FiltersTabsSortAndAudienceIsolation(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	adminID := env.createUser(t, "cat_admin", "internal", "Pass12345!", web.RoleLearningAdmin)
	instID := env.createUser(t, "cat_inst", "internal", "Pass12345!", web.RoleInstructor)
	_ = env.createUser(t, "cat_ext", "external", "Pass12345!", web.RoleLearner)
	_ = env.createUser(t, "cat_int", "internal", "Pass12345!", web.RoleLearner)

	slugPrefix := strings.ReplaceAll(strings.ToLower(env.prefix), "_", "-")
	pubCode := strings.ToUpper(env.prefix) + "CPUB"
	pubSlug := slugPrefix + "cpub"
	pubTitle := "Catalog Publik " + env.prefix
	pubID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code:           pubCode,
		Slug:           pubSlug,
		Title:          pubTitle,
		Summary:        "Ringkasan kursus publik untuk uji katalog.",
		Status:         "published",
		Audience:       "all",
		EnrollmentMode: "self_enroll", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create public course: %v", err)
	}
	if err := env.courseSvc.AssignInstructor(ctx, adminID, pubID, instID, "127.0.0.1", "Pass12345!"); err != nil {
		t.Fatalf("assign instructor: %v", err)
	}
	modID, err := env.modSvc.Create(ctx, adminID, pubID, "Modul Katalog", "", 1, true, "127.0.0.1")
	if err != nil {
		t.Fatalf("create module: %v", err)
	}
	if _, err := env.lesSvc.CreateLesson(ctx, adminID, modID, lesson.SaveLessonInput{
		Title: "Pelajaran Katalog", ContentType: "article", BodyMarkdown: "Konten", SortOrder: 1, IsPublished: true,
	}, "127.0.0.1"); err != nil {
		t.Fatalf("create lesson: %v", err)
	}
	if _, err := env.schedSvc.Create(ctx, adminID, schedule.SaveInput{
		CourseID:     pubID,
		Title:        "Batch Katalog",
		DeliveryMode: "online",
		StartsAtStr:  "2027-07-01T09:00",
		EndsAtStr:    "2027-07-01T12:00",
		CapacityStr:  "18",
		Status:       "scheduled",
	}, "127.0.0.1"); err != nil {
		t.Fatalf("create schedule: %v", err)
	}

	intCode := strings.ToUpper(env.prefix) + "CINT"
	intSlug := slugPrefix + "cint"
	intTitle := "Catalog Internal Rahasia " + env.prefix
	intID, err := env.courseSvc.Create(ctx, adminID, course.SaveInput{
		Code:           intCode,
		Slug:           intSlug,
		Title:          intTitle,
		Summary:        "Kursus internal untuk uji tab dan isolasi.",
		Status:         "published",
		Audience:       "internal_only",
		EnrollmentMode: "admin_only", RequireMandatoryLessons: true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create internal course: %v", err)
	}
	if _, err := env.schedSvc.Create(ctx, adminID, schedule.SaveInput{
		CourseID:     intID,
		Title:        "Batch Internal",
		DeliveryMode: "onsite",
		StartsAtStr:  "2027-07-02T09:00",
		EndsAtStr:    "2027-07-02T12:00",
		CapacityStr:  "5",
		Status:       "scheduled",
	}, "127.0.0.1"); err != nil {
		t.Fatalf("create internal schedule: %v", err)
	}

	// 1. Guest GET /courses renders new Figma catalog layout, hides internal course & Internal tab.
	guestClient := newClient(t)
	_, stGuest, bodyGuest := getWithCSRF(t, guestClient, env.server.URL+"/courses")
	if stGuest != http.StatusOK {
		t.Fatalf("guest GET /courses: expected 200, got %d", stGuest)
	}
	for _, want := range []string{
		"Katalog",
		"kursus",
		"Judul, topik, atau instruktur",
		"Semua kode kursus",
		pubTitle,
		"User cat_inst",
		"1 pelajaran",
		"18 kursi tersisa",
	} {
		if !strings.Contains(bodyGuest, want) {
			t.Fatalf("expected guest /courses to contain %q", want)
		}
	}
	if strings.Contains(bodyGuest, intTitle) || strings.Contains(bodyGuest, "audience=internal") {
		t.Fatalf("guest /courses leaked internal course or Internal tab")
	}

	// 2. Search by instructor name finds the public course; external user cannot access internal via query.
	_, stSearch, bodySearch := getWithCSRF(t, guestClient, env.server.URL+"/courses?q=cat_inst")
	if stSearch != http.StatusOK || !strings.Contains(bodySearch, pubTitle) {
		t.Fatalf("expected instructor search to match %q (status=%d)", pubTitle, stSearch)
	}
	extClient := loginUser(t, env, "cat_ext", "Pass12345!")
	_, stExtInt, bodyExtInt := getWithCSRF(t, extClient, env.server.URL+"/courses?audience=internal&topic="+url.QueryEscape(intCode))
	if stExtInt != http.StatusOK || strings.Contains(bodyExtInt, intTitle) {
		t.Fatalf("external user leaked internal course via filter params")
	}

	// 3. Internal user sees both courses, Internal tab, audience filter, and seats_desc sort.
	intClient := loginUser(t, env, "cat_int", "Pass12345!")
	_, stInt, bodyInt := getWithCSRF(t, intClient, env.server.URL+"/courses?sort=seats_desc")
	if stInt != http.StatusOK {
		t.Fatalf("internal GET /courses: expected 200, got %d", stInt)
	}
	if !strings.Contains(bodyInt, pubTitle) || !strings.Contains(bodyInt, intTitle) || !strings.Contains(bodyInt, "audience=internal") {
		t.Fatalf("expected internal /courses to show public, internal, and Internal tab")
	}
	if strings.Index(bodyInt, pubTitle) > strings.Index(bodyInt, intTitle) {
		t.Fatalf("expected seats_desc sort to place %q (18 seats) before %q (5 seats)", pubTitle, intTitle)
	}

	_, stIntOnly, bodyIntOnly := getWithCSRF(t, intClient, env.server.URL+"/courses?audience=internal")
	if stIntOnly != http.StatusOK || !strings.Contains(bodyIntOnly, intTitle) || strings.Contains(bodyIntOnly, pubTitle) {
		t.Fatalf("expected audience=internal to show only %q", intTitle)
	}

	// 4. HTMX request returns partial fragment without full HTML shell.
	htmxReq, err := http.NewRequest(http.MethodGet, env.server.URL+"/courses?audience=public&topic="+url.QueryEscape(pubCode), nil)
	if err != nil {
		t.Fatalf("new HTMX request: %v", err)
	}
	htmxReq.Header.Set("HX-Request", "true")
	htmxResp, err := intClient.Do(htmxReq)
	if err != nil {
		t.Fatalf("HTMX GET /courses: %v", err)
	}
	defer htmxResp.Body.Close()
	htmxBytes, _ := io.ReadAll(htmxResp.Body)
	htmxBody := string(htmxBytes)
	if htmxResp.StatusCode != http.StatusOK {
		t.Fatalf("HTMX GET /courses: expected 200, got %d", htmxResp.StatusCode)
	}
	if strings.Contains(htmxBody, "<html") {
		t.Fatal("expected HTMX response to return partial without <html> shell")
	}
	if !strings.Contains(htmxBody, pubTitle) || !strings.Contains(htmxBody, "1 kursus · 18 kursi tersisa") {
		t.Fatalf("expected HTMX partial to include %q and summary line", pubTitle)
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
