package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Pinger checks database availability for health endpoints.
type Pinger interface {
	Ping(ctx context.Context) error
}

// HealthReport is the deep /healthz verdict. OK requires every leg: the
// database answers, its live schema version equals the version this binary
// was built for, a rolled-back write transaction succeeds, and storage is
// writable by the app user. A shallow ping once declared a rollback healthy
// while every write was broken; this report exists so that cannot recur.
type HealthReport struct {
	DatabaseUp     bool
	SchemaVersion  int64
	ExpectedSchema int64
	SchemaOK       bool
	WriteOK        bool
	StorageOK      bool
}

// OK reports whether every health leg passed.
func (h HealthReport) OK() bool {
	return h.DatabaseUp && h.SchemaOK && h.WriteOK && h.StorageOK
}

// DashboardPendingReg represents an external registration awaiting admin review on /dashboard.
type DashboardPendingReg struct {
	ID             int64
	ApplicantName  string
	ApplicantEmail string
	Organization   string
	SubmittedAt    string
}

// DashboardAuditItem represents a recent audit log entry shown to super_admin on /dashboard.
type DashboardAuditItem struct {
	ActorName  string
	Action     string
	EntityType string
	CreatedAt  string
}

// DashboardInstructorCourse summarizes an assigned course for instructors on /dashboard.
type DashboardInstructorCourse struct {
	CourseID          int64
	Code              string
	Title             string
	Status            string
	ActiveLearners    int
	CompletedLearners int
}

// DashboardUpcomingSchedule summarizes an upcoming training session for instructors on /dashboard.
type DashboardUpcomingSchedule struct {
	ScheduleID    int64
	CourseID      int64
	CourseTitle   string
	Title         string
	DeliveryMode  string
	StartsAt      string
	EnrolledCount int
}

// DashboardLearnerCourse summarizes an enrolled course and mandatory lesson progress for learners on /dashboard.
type DashboardLearnerCourse struct {
	EnrollmentID     int64
	CourseID         int64
	CourseCode       string
	CourseSlug       string
	CourseTitle      string
	Status           string
	CompletedLessons int
	TotalLessons     int
	ProgressPct      int
	ScheduleTitle    string
}

// DashboardStats holds optional role-scoped KPI summary counts and actionable rows rendered on /dashboard.
type DashboardStats struct {
	LoadError                   bool
	HasAdmin                    bool
	TotalUsers                  int
	ActiveUsers                 int
	PendingRegs                 int
	PublishedCourses            int
	DraftCourses                int
	ActiveEnrollments           int
	CompletedEnrolls            int
	ActiveCertificates          int
	FailedCertPDFs              int
	UpcomingSchedules           int
	RecentPendingRegs           []DashboardPendingReg
	RecentAuditLogs             []DashboardAuditItem
	HasInstructor               bool
	InstructorCourseCount       int
	InstructorActiveLearners    int
	InstructorCompletedLearners int
	InstructorUpcomingCount     int
	InstructorCourses           []DashboardInstructorCourse
	InstructorSchedules         []DashboardUpcomingSchedule
	HasLearner                  bool
	LearnerCourses              int
	LearnerActive               int
	LearnerCompleted            int
	LearnerCerts                int
	LearnerEnrolls              []DashboardLearnerCourse
}

// DashboardStatsProvider loads role-appropriate dashboard metrics without importing report from web.
type DashboardStatsProvider interface {
	GetDashboardStats(ctx context.Context, p *Principal) (DashboardStats, error)
}

// Dependencies groups shared services needed to build the HTTP router.
type Dependencies struct {
	Logger            *slog.Logger
	IsProduction      bool
	SessionCookieName string
	TrustedProxies    []netip.Prefix
	DB                Pinger
	// HealthCheck, when set, is the deep health probe behind /healthz
	// (schema compatibility + write path + storage). When nil, /healthz
	// falls back to a plain DB ping (unit tests, minimal wiring).
	HealthCheck func(ctx context.Context) HealthReport
	// Version is the deployed release identity reported by /healthz so
	// deploy/rollback health checks can prove the NEW binary is serving,
	// not merely that something answers on the port.
	Version string
	// BaseURL is the configured public origin (APP_BASE_URL) used for
	// absolute og:image URLs; never derived from the Host header.
	BaseURL         string
	SessionResolver SessionResolver
	DashboardStats  DashboardStatsProvider
	Branding        BrandingProvider
	LandingCourses  LandingCourseProvider
	PublicSchedules PublicScheduleProvider
	RegisterRoutes  func(r chi.Router)
	// RegisterAPIRoutes mounts the JSON API in its own group with only
	// session loading: no CSRF, no web password-change redirect, no
	// branding — the API answers every failure as JSON itself.
	RegisterAPIRoutes func(r chi.Router)
	// UploadAuthorizer authorizes large multipart uploads per target
	// course before the CSRF middleware spools the body.
	UploadAuthorizer UploadAuthorizer
	// Optional public web rate limiters so the server can periodically clean
	// expired entries. When nil, defaults are created inside the router.
	PublicAnonLimiter   *RateLimiter
	PublicAuthedLimiter *RateLimiter
	// Optional HTTP metrics collector (latency percentiles and status counts).
	HTTPMetrics *HTTPMetrics
}

// NewRouter constructs the root Chi router with baseline middleware, auth/CSRF layers, static assets, and routes.
func NewRouter(deps Dependencies) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(TrustedRealIP(deps.TrustedProxies))
	if deps.Logger != nil {
		r.Use(RequestLogger(deps.Logger))
	}
	if deps.HTTPMetrics != nil {
		r.Use(deps.HTTPMetrics.Middleware())
	}
	r.Use(middleware.Recoverer)
	r.Use(SecurityHeaders(deps.IsProduction))
	r.Use(RequestTimeout(30*time.Second, 5*time.Minute))
	r.Use(GzipMiddleware)

	// Embedded assets are preloaded (and text assets pre-gzipped) in
	// assets.go; the handler serves ETag/Last-Modified validators and
	// immutable caching for content-hashed (?v=) URLs.
	r.Handle("/static/*", StaticHandler())
	r.Get("/healthz", handleHealthz(deps.DB, deps.HealthCheck, deps.Version))
	r.Head("/healthz", handleHealthz(deps.DB, deps.HealthCheck, deps.Version))

	if deps.RegisterAPIRoutes != nil {
		r.Group(func(apiRouter chi.Router) {
			apiRouter.Use(LoadSession(deps.SessionCookieName, deps.SessionResolver))
			deps.RegisterAPIRoutes(apiRouter)
		})
	}

	brandedNotFound := notFoundPage(deps)
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		// Programs calling the API and missing assets get a plain 404;
		// only people browsing get the branded page.
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/static/") {
			http.NotFound(w, r)
			return
		}
		brandedNotFound.ServeHTTP(w, r)
	})

	r.Group(func(webRouter chi.Router) {
		webRouter.Use(TrackCurrentPath)
		webRouter.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(WithBaseURL(r.Context(), deps.BaseURL)))
			})
		})
		webRouter.Use(LoadBranding(deps.Branding))
		webRouter.Use(LoadSession(deps.SessionCookieName, deps.SessionResolver))
		webRouter.Use(PublicRateLimitMiddleware(deps.PublicAnonLimiter, deps.PublicAuthedLimiter))
		webRouter.Use(CSRFMiddleware(deps.IsProduction, deps.UploadAuthorizer))
		webRouter.Use(RequirePasswordChanged)

		webRouter.Get("/", func(w http.ResponseWriter, r *http.Request) {
			var liveCourses []LandingCourse
			loadErr := false
			if deps.LandingCourses != nil {
				loaded, err := deps.LandingCourses.ListLandingCourses(r.Context(), PrincipalFromContext(r.Context()), 4)
				if err != nil {
					slog.Warn("load landing courses failed", "error", err)
					loadErr = true
				} else {
					liveCourses = loaded
				}
			}
			showcase := BuildLandingShowcase(liveCourses, loadErr)
			schedules, _ := loadPublicSchedules(r, deps.PublicSchedules, 4)
			Render(w, r, http.StatusOK, HomePage(showcase, schedules))
		})
		webRouter.Head("/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
		})

		registerPublicPages(webRouter, deps.PublicSchedules)

		webRouter.With(RequireAuth).Get("/dashboard", func(w http.ResponseWriter, r *http.Request) {
			p := PrincipalFromContext(r.Context())
			var stats DashboardStats
			if deps.DashboardStats != nil {
				if loaded, err := deps.DashboardStats.GetDashboardStats(r.Context(), p); err == nil {
					stats = loaded
				} else {
					slog.Warn("load dashboard stats failed", "user_id", p.UserID, "error", err)
					stats.LoadError = true
				}
			}
			Render(w, r, http.StatusOK, DashboardPage(p, stats))
		})

		if deps.RegisterRoutes != nil {
			deps.RegisterRoutes(webRouter)
		}
	})

	return r
}

// notFoundPage renders the branded 404 with the visitor's own navigation.
func notFoundPage(deps Dependencies) http.Handler {
	render := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backURL := "/"
		if PrincipalFromContext(r.Context()) != nil {
			backURL = "/dashboard"
		}
		Render(w, r, http.StatusNotFound, ErrorPage(
			"Halaman tidak ditemukan",
			"Alamat yang Anda buka tidak ada atau sudah dipindahkan. Periksa kembali tautannya, atau mulai lagi dari halaman utama.",
			backURL,
		))
	})
	return chi.Chain(
		TrackCurrentPath,
		LoadBranding(deps.Branding),
		LoadSession(deps.SessionCookieName, deps.SessionResolver),
		PublicRateLimitMiddleware(deps.PublicAnonLimiter, deps.PublicAuthedLimiter),
		CSRFMiddleware(deps.IsProduction, deps.UploadAuthorizer),
	).Handler(render)
}

func handleHealthz(db Pinger, healthCheck func(ctx context.Context) HealthReport, version string) http.HandlerFunc {
	if version == "" {
		version = "dev"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")

		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()

		body := map[string]any{"version": version}
		status := http.StatusServiceUnavailable
		if healthCheck != nil {
			rep := healthCheck(ctx)
			body["database"] = map[bool]string{true: "up", false: "down"}[rep.DatabaseUp]
			body["schema_version"] = rep.SchemaVersion
			body["expected_schema"] = rep.ExpectedSchema
			body["schema"] = map[bool]string{true: "ok", false: "mismatch"}[rep.SchemaOK]
			body["write"] = map[bool]string{true: "ok", false: "fail"}[rep.WriteOK]
			body["storage"] = map[bool]string{true: "ok", false: "fail"}[rep.StorageOK]
			if rep.OK() {
				body["status"] = "ok"
				status = http.StatusOK
			} else {
				body["status"] = "degraded"
			}
		} else if db != nil && db.Ping(ctx) == nil {
			body["status"] = "ok"
			body["database"] = "up"
			status = http.StatusOK
		} else {
			body["status"] = "degraded"
			body["database"] = "down"
		}
		w.WriteHeader(status)
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}
}
