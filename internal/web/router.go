package web

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	webassets "inpartner-lms/web"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Pinger checks database availability for health endpoints.
type Pinger interface {
	Ping(ctx context.Context) error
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
	AppEnv            string
	SessionCookieName string
	TrustedProxies    []netip.Prefix
	DB                Pinger
	SessionResolver   SessionResolver
	DashboardStats    DashboardStatsProvider
	Branding          BrandingProvider
	LandingCourses    LandingCourseProvider
	RegisterRoutes    func(r chi.Router)
}

// NewRouter constructs the root Chi router with baseline middleware, auth/CSRF layers, static assets, and routes.
func NewRouter(deps Dependencies) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(TrustedRealIP(deps.TrustedProxies))
	if deps.Logger != nil {
		r.Use(RequestLogger(deps.Logger))
	}
	r.Use(middleware.Recoverer)
	r.Use(SecurityHeaders(deps.IsProduction))
	r.Use(RequestTimeout(30*time.Second, 5*time.Minute))

	staticSub, err := fs.Sub(webassets.StaticFS, "static")
	if err != nil {
		panic("embed static subfs: " + err.Error())
	}
	r.Handle("/static/*", http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))
	r.Get("/healthz", handleHealthz(deps.DB))
	r.Head("/healthz", handleHealthz(deps.DB))

	r.Group(func(webRouter chi.Router) {
		webRouter.Use(TrackCurrentPath)
		webRouter.Use(LoadBranding(deps.Branding))
		webRouter.Use(LoadSession(deps.SessionCookieName, deps.SessionResolver))
		webRouter.Use(CSRFMiddleware(deps.IsProduction))
		webRouter.Use(RequirePasswordChanged)

		webRouter.Get("/", func(w http.ResponseWriter, r *http.Request) {
			var liveCourses []LandingCourse
			if deps.LandingCourses != nil {
				viewerCategory := ""
				if p := PrincipalFromContext(r.Context()); p != nil && (p.Category == "internal" || p.IsAdmin()) {
					viewerCategory = "internal"
				}
				loaded, err := deps.LandingCourses.ListLandingCourses(r.Context(), viewerCategory, 8)
				if err != nil {
					slog.Warn("load landing courses failed", "error", err)
				} else {
					liveCourses = loaded
				}
			}
			showcase := BuildLandingShowcase(liveCourses)
			Render(w, r, http.StatusOK, HomePage(deps.AppEnv, showcase))
		})
		webRouter.Head("/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
		})
		webRouter.Get("/partials/status", handlePartialStatus(deps.DB))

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

func handleHealthz(db Pinger) http.HandlerFunc {
	writeHealthJSON := func(w http.ResponseWriter, r *http.Request, status int, dbState, appState string) {
		w.WriteHeader(status)
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":   appState,
			"database": dbState,
		})
	}

	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")

		if db == nil {
			writeHealthJSON(w, r, http.StatusServiceUnavailable, "down", "degraded")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			writeHealthJSON(w, r, http.StatusServiceUnavailable, "down", "degraded")
			return
		}

		writeHealthJSON(w, r, http.StatusOK, "up", "ok")
	}
}

func handlePartialStatus(db Pinger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if db == nil {
			Render(w, r, http.StatusServiceUnavailable, StatusBadge(false, "Database belum terhubung."))
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			Render(w, r, http.StatusServiceUnavailable, StatusBadge(false, "Koneksi database gagal diperiksa."))
			return
		}

		Render(w, r, http.StatusOK, StatusBadge(true, "Koneksi PostgreSQL aktif dan sehat."))
	}
}
