package web

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	webassets "inpartner-lms/web"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Pinger checks database availability for health endpoints.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Dependencies groups shared services needed to build the HTTP router.
type Dependencies struct {
	Logger            *slog.Logger
	IsProduction      bool
	AppEnv            string
	SessionCookieName string
	DB                Pinger
	SessionResolver   SessionResolver
	RegisterRoutes    func(r chi.Router)
}

// NewRouter constructs the root Chi router with baseline middleware, auth/CSRF layers, static assets, and routes.
func NewRouter(deps Dependencies) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	if deps.Logger != nil {
		r.Use(RequestLogger(deps.Logger))
	}
	r.Use(middleware.Recoverer)
	r.Use(SecurityHeaders(deps.IsProduction))
	r.Use(middleware.Timeout(30 * time.Second))

	staticSub, err := fs.Sub(webassets.StaticFS, "static")
	if err != nil {
		panic("embed static subfs: " + err.Error())
	}
	r.Handle("/static/*", http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))
	r.Get("/healthz", handleHealthz(deps.DB))

	r.Group(func(webRouter chi.Router) {
		webRouter.Use(LoadSession(deps.SessionCookieName, deps.SessionResolver))
		webRouter.Use(CSRFMiddleware(deps.IsProduction))
		webRouter.Use(RequirePasswordChanged)

		webRouter.Get("/", func(w http.ResponseWriter, r *http.Request) {
			Render(w, r, http.StatusOK, HomePage(deps.AppEnv))
		})
		webRouter.Get("/partials/status", handlePartialStatus(deps.DB))

		webRouter.With(RequireAuth).Get("/dashboard", func(w http.ResponseWriter, r *http.Request) {
			p := PrincipalFromContext(r.Context())
			Render(w, r, http.StatusOK, DashboardPage(p))
		})

		if deps.RegisterRoutes != nil {
			deps.RegisterRoutes(webRouter)
		}
	})

	return r
}

func handleHealthz(db Pinger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")

		if db == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status":   "degraded",
				"database": "down",
			})
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status":   "degraded",
				"database": "down",
			})
			return
		}

		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":   "ok",
			"database": "up",
		})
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
