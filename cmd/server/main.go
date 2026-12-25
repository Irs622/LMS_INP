package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"inpartner-lms/internal/api"
	"inpartner-lms/internal/assessment"
	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/buildinfo"
	"inpartner-lms/internal/certificate"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/course"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/lesson"
	"inpartner-lms/internal/module"
	"inpartner-lms/internal/progress"
	"inpartner-lms/internal/registration"
	"inpartner-lms/internal/report"
	"inpartner-lms/internal/role"
	"inpartner-lms/internal/schedule"
	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/user"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	// `server version` prints the build-time stamp so deploy/rollback can
	// verify artifact identity from the binary itself, not a VERSION file.
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(buildinfo.Version)
		return
	}
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}

	// Display formatting in templates uses time.Local; pin it to the
	// configured application timezone so a UTC VPS renders WIB times.
	// Core parse/format paths receive cfg.Location explicitly.
	time.Local = cfg.Location

	logger := cfg.NewLogger()
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Workers use their own lifecycle context so SIGTERM drains HTTP first
	// without immediately aborting in-flight certificate PDF renders or
	// assessment expiry batches; workersStop fires right after HTTP stops.
	workerCtx, workersStop := context.WithCancel(context.Background())
	defer workersStop()

	pool, err := database.ConnectWithPoolConfig(ctx, cfg.DatabaseURL, int32(cfg.DBMaxConns), int32(cfg.DBMinConns))
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	store, err := storage.NewLocalStore(cfg.StorageDir)
	if err != nil {
		logger.Error("failed to initialize local storage", "dir", cfg.StorageDir, "error", err)
		os.Exit(1)
	}

	roleSvc := role.NewService(pool)
	authSvc := auth.NewService(pool, cfg.SessionTTL, cfg.SessionIdleTimeout)
	authSvc.SetMFAKey(cfg.MFAEncryptionKey)
	regSvc := registration.NewService(pool)
	userSvc := user.NewService(pool, roleSvc)
	userSvc.SetStore(store)
	courseSvc := course.NewService(pool, store)
	moduleSvc := module.NewService(pool, store)
	lessonSvc := lesson.NewService(pool, store)
	enrollmentSvc := enrollment.NewService(pool)
	certSvc := certificate.NewService(pool, store, cfg.BaseURL, cfg.Location)
	progressSvc := progress.NewService(pool, certSvc)
	enrollmentSvc.SetCompletionEvaluator(progressSvc)
	courseSvc.SetCompletionRecomputer(progressSvc)
	moduleSvc.SetCompletionRecomputer(progressSvc)
	lessonSvc.SetCompletionRecomputer(progressSvc)
	assessmentSvc := assessment.NewService(pool, progressSvc)
	scheduleSvc := schedule.NewService(pool, cfg.Location, progressSvc)
	reportSvc := report.NewService(pool, cfg.Location)

	// Failed logins per IP+email; auth.Handler adds a looser per-IP cap.
	rateLimiter := web.NewLoginRateLimiter(5, 5*time.Minute)
	// Public registration: at most 10 attempts/hour per IP and per email.
	registrationLimiter := web.NewRateLimiter(10, time.Hour)
	publicAnonLimiter := web.NewRateLimiter(240, time.Minute)
	publicAuthedLimiter := web.NewRateLimiter(600, time.Minute)

	roleHandler := role.NewHandler(roleSvc)
	authHandler := auth.NewHandler(authSvc, rateLimiter, cfg.SessionCookieName, cfg.SessionTTL, cfg.IsProduction())
	regHandler := registration.NewHandler(regSvc, registrationLimiter)
	userHandler := user.NewHandler(userSvc, roleSvc)
	courseHandler := course.NewHandler(courseSvc, store, enrollmentSvc)
	moduleHandler := module.NewHandler(moduleSvc, courseSvc)
	lessonHandler := lesson.NewHandler(lessonSvc, courseSvc, moduleSvc, enrollmentSvc)
	scheduleHandler := schedule.NewHandler(scheduleSvc, courseSvc)
	enrollmentHandler := enrollment.NewHandler(enrollmentSvc, courseSvc, lessonSvc, scheduleSvc, progressSvc, assessmentSvc)
	progressHandler := progress.NewHandler(progressSvc)
	assessmentHandler := assessment.NewHandler(assessmentSvc, courseSvc, moduleSvc)
	certHandler := certificate.NewHandler(certSvc, courseSvc)
	reportHandler := report.NewHandler(reportSvc, courseSvc)
	apiHandler := api.NewHandler(api.Dependencies{
		Courses: courseSvc, Schedules: scheduleSvc, Enrollments: enrollmentSvc,
		Progress: progressSvc, Reports: reportSvc, Certificates: certSvc,
		DB: pool, DocsEnabled: cfg.APIDocsEnabled, Auditor: reportSvc,
	})

	httpMetrics := web.NewHTTPMetrics()

	var workers sync.WaitGroup
	startWorker := func(fn func()) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			fn()
		}()
	}
	startWorker(func() { runSessionCleanupLoop(workerCtx, authSvc, logger) })
	startWorker(func() {
		runRateLimiterCleanupLoop(workerCtx, rateLimiter, authHandler.IPLimiter(), authHandler.ChangeLimiter(), authHandler.MFALimiter(), authHandler.MFAAccountLimiter(), registrationLimiter, publicAnonLimiter, publicAuthedLimiter, apiHandler.Limiter())
	})
	startWorker(func() { runCertificatePDFWorker(workerCtx, certSvc, logger) })
	startWorker(func() { runAssessmentExpiryLoop(workerCtx, assessmentSvc, logger) })
	startWorker(func() { runMetricsLoop(workerCtx, pool, certSvc, httpMetrics, logger, metricsInterval) })

	router := web.NewRouter(web.Dependencies{
		Logger:              logger,
		IsProduction:        cfg.IsProduction(),
		SessionCookieName:   cfg.SessionCookieName,
		TrustedProxies:      cfg.TrustedProxies,
		DB:                  pool,
		HealthCheck:         deepHealthCheck(pool, store),
		Version:             cfg.AppVersion,
		BaseURL:             cfg.BaseURL,
		SessionResolver:     authSvc,
		DashboardStats:      reportSvc,
		Branding:            reportSvc,
		LandingCourses:      courseSvc,
		PublicSchedules:     scheduleSvc,
		PublicAnonLimiter:   publicAnonLimiter,
		PublicAuthedLimiter: publicAuthedLimiter,
		HTTPMetrics:         httpMetrics,
		RegisterRoutes: func(r chi.Router) {
			authHandler.RegisterRoutes(r)
			regHandler.RegisterRoutes(r)
			userHandler.RegisterRoutes(r)
			roleHandler.RegisterRoutes(r)
			courseHandler.RegisterRoutes(r)
			moduleHandler.RegisterRoutes(r)
			lessonHandler.RegisterRoutes(r)
			scheduleHandler.RegisterRoutes(r)
			enrollmentHandler.RegisterRoutes(r)
			progressHandler.RegisterRoutes(r)
			assessmentHandler.RegisterRoutes(r)
			certHandler.RegisterRoutes(r)
			reportHandler.RegisterRoutes(r)
		},
		RegisterAPIRoutes: func(r chi.Router) {
			apiHandler.RegisterRoutes(r)
		},
		// Per-course upload authorization BEFORE the CSRF middleware
		// spools a 52 MiB multipart body to disk.
		UploadAuthorizer: func(r *http.Request, p *web.Principal) bool {
			rest := strings.TrimPrefix(r.URL.Path, "/manage/lessons/")
			idStr, ok := strings.CutSuffix(rest, "/materials")
			if !ok {
				return false
			}
			lessonID, err := strconv.ParseInt(idStr, 10, 64)
			if err != nil || lessonID <= 0 {
				return false
			}
			l, err := lessonSvc.GetLesson(r.Context(), lessonID)
			if err != nil {
				return false
			}
			allowed, err := courseSvc.CanManageCourse(r.Context(), p, l.CourseID)
			return err == nil && allowed
		},
	})

	srv := &http.Server{
		Addr:              cfg.AppAddr,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Minute,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting INPARTNER LMS server", "addr", cfg.AppAddr, "env", cfg.AppEnv)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("http server error", "error", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutting down server gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", "error", err)
		}
		// Give background workers their own drain budget after HTTP stops accepting
		// requests so in-flight PDF renders/claims are not cut off by HTTP draining.
		workersStop()
		workersCtx, cancelWorkers := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelWorkers()
		workersDone := make(chan struct{})
		go func() {
			workers.Wait()
			close(workersDone)
		}()
		select {
		case <-workersDone:
		case <-workersCtx.Done():
			logger.Warn("timed out waiting for background workers to stop")
		}
	}

	logger.Info("server stopped")
}

func runSessionCleanupLoop(ctx context.Context, authSvc *auth.Service, logger *slog.Logger) {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cleanCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			deleted, err := authSvc.CleanupExpiredSessions(cleanCtx)
			cancel()
			if err != nil {
				logger.Warn("session cleanup failed", "error", err)
			} else if deleted > 0 {
				logger.Info("cleaned expired sessions", "deleted", deleted)
			}
		}
	}
}

func runRateLimiterCleanupLoop(ctx context.Context, limiters ...*web.LoginRateLimiter) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, limiter := range limiters {
				limiter.Cleanup()
			}
		}
	}
}

func runCertificatePDFWorker(ctx context.Context, certSvc *certificate.Service, logger *slog.Logger) {
	run := func() {
		cleanCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		rendered := certSvc.ProcessPendingPDFs(cleanCtx)
		cancel()
		if rendered > 0 {
			logger.Info("rendered pending certificate PDFs", "count", rendered)
		}
	}

	// Once at startup so PDFs left pending/failed-due by a previous run
	// (deploy, crash) are retried immediately instead of after a minute.
	run()

	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// runAssessmentExpiryLoop auto-submits expired attempts from their drafts
// so learners who never return still get graded at the deadline.
func runAssessmentExpiryLoop(ctx context.Context, svc *assessment.Service, logger *slog.Logger) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cleanCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			finalized, err := svc.FinalizeExpiredAttempts(cleanCtx, 100)
			cancel()
			if err != nil {
				logger.Warn("finalize expired attempts failed", "error", err)
			} else if finalized > 0 {
				logger.Info("auto-submitted expired attempts", "count", finalized)
			}
		}
	}
}

// deepHealthCheck builds the /healthz probe: DB ping + live schema version
// must equal this binary's expected schema + rolled-back write transaction
// + storage writable as the app user. Results are cached briefly so a
// polling monitor cannot turn the probe into disk/DB churn, while deploy
// health checks still see fresh state within seconds.
func deepHealthCheck(pool *pgxpool.Pool, store *storage.LocalStore) func(context.Context) web.HealthReport {
	expected := database.ExpectedSchemaVersion()
	var mu sync.Mutex
	var cached web.HealthReport
	var cachedAt time.Time
	return func(ctx context.Context) web.HealthReport {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(cachedAt) < 5*time.Second && !cachedAt.IsZero() {
			return cached
		}
		rep := web.HealthReport{ExpectedSchema: expected}
		live, err := database.HealthProbe(ctx, pool)
		rep.SchemaVersion = live
		// HealthProbe returns the live version once ping+schema read
		// succeeded; a write-probe failure still reports the version.
		rep.DatabaseUp = live > 0 || err == nil
		rep.SchemaOK = err == nil && live == expected
		rep.WriteOK = err == nil
		if err != nil && live == expected {
			// Schema matches but the write probe failed: database is up,
			// schema is right, writes are broken.
			rep.DatabaseUp = true
			rep.SchemaOK = true
		}
		rep.StorageOK = store.CheckWritable() == nil
		cached, cachedAt = rep, time.Now()
		return rep
	}
}
