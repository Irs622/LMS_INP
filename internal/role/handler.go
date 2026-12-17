package role

import (
	"log/slog"
	"net/http"

	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves Super Admin role inspection views.
type Handler struct {
	svc *Service
}

// NewHandler constructs a role Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// RegisterRoutes mounts role management routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.With(web.RequireRole(web.RoleSuperAdmin)).Get("/admin/roles", h.listRoles)
}

func (h *Handler) listRoles(w http.ResponseWriter, r *http.Request) {
	roles, err := h.svc.ListWithCounts(r.Context())
	if err != nil {
		slog.Error("list roles failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500 — Kesalahan Sistem", "Gagal memuat daftar role.", "/dashboard"))
		return
	}
	web.Render(w, r, http.StatusOK, RolesPage(roles))
}
