package user

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"inpartner-lms/internal/role"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves authenticated profile and admin user management endpoints.
type Handler struct {
	svc     *Service
	roleSvc *role.Service
}

// NewHandler constructs a user Handler.
func NewHandler(svc *Service, roleSvc *role.Service) *Handler {
	return &Handler{svc: svc, roleSvc: roleSvc}
}

// RegisterRoutes mounts profile and admin user management routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Group(func(authGroup chi.Router) {
		authGroup.Use(web.RequireAuth)
		authGroup.Get("/profile", h.showProfile)
		authGroup.Post("/profile", h.updateProfile)
		authGroup.Post("/profile/avatar", h.uploadAvatar)
		authGroup.Post("/profile/avatar/delete", h.deleteAvatar)
		authGroup.Get("/users/{id}/avatar", h.serveAvatar)
	})

	r.Group(func(admin chi.Router) {
		admin.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin))
		admin.Get("/admin/users", h.listAdmin)
		admin.Get("/admin/users/new", h.showCreateForm)
		admin.Post("/admin/users", h.createInternal)
		admin.Get("/admin/users/{id}/edit", h.showEditForm)
		admin.Post("/admin/users/{id}", h.updateUser)
		admin.Post("/admin/users/{id}/status", h.updateStatus)
		admin.Post("/admin/users/{id}/reset-password", h.resetPassword)
		admin.Post("/admin/users/{id}/reset-mfa", h.resetMFA)
	})
}

func (h *Handler) showProfile(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	u, err := h.svc.GetByID(r.Context(), p.UserID)
	if err != nil {
		slog.Error("load profile failed", "user_id", p.UserID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat data profil.", "/dashboard"))
		return
	}
	flash := ""
	switch r.URL.Query().Get("flash") {
	case "updated":
		flash = "Profil berhasil diperbarui."
	case "avatar_updated":
		flash = "Foto profil berhasil diperbarui."
	case "avatar_removed":
		flash = "Foto profil berhasil dihapus."
	}
	web.Render(w, r, http.StatusOK, ProfilePage(u, "", flash))
}

func (h *Handler) uploadAvatar(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, MaxAvatarBytes+(512<<10))
	if err := r.ParseMultipartForm(MaxAvatarBytes); err != nil {
		u, _ := h.svc.GetByID(r.Context(), p.UserID)
		web.Render(w, r, http.StatusBadRequest, ProfilePage(u, "Ukuran file terlalu besar atau permintaan tidak valid (maks. 2 MB).", ""))
		return
	}
	file, _, err := r.FormFile("avatar")
	if err != nil {
		u, _ := h.svc.GetByID(r.Context(), p.UserID)
		web.Render(w, r, http.StatusBadRequest, ProfilePage(u, "Pilih file foto JPG atau PNG terlebih dahulu.", ""))
		return
	}
	defer func() { _ = file.Close() }()

	raw, err := io.ReadAll(io.LimitReader(file, MaxAvatarBytes+1))
	if err != nil {
		u, _ := h.svc.GetByID(r.Context(), p.UserID)
		web.Render(w, r, http.StatusBadRequest, ProfilePage(u, "Gagal membaca file foto profil.", ""))
		return
	}
	if err := h.svc.UpdateOwnAvatar(r.Context(), p.UserID, raw); err != nil {
		u, _ := h.svc.GetByID(r.Context(), p.UserID)
		status := http.StatusUnprocessableEntity
		if !errors.Is(err, ErrValidation) {
			slog.Error("update avatar failed", "user_id", p.UserID, "error", err)
			status = http.StatusInternalServerError
		}
		web.Render(w, r, status, ProfilePage(u, web.SafeErrorMessage(status, err), ""))
		return
	}
	web.Redirect(w, r, "/profile?flash=avatar_updated")
}

func (h *Handler) deleteAvatar(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	if err := h.svc.RemoveOwnAvatar(r.Context(), p.UserID); err != nil {
		slog.Error("remove avatar failed", "user_id", p.UserID, "error", err)
		u, _ := h.svc.GetByID(r.Context(), p.UserID)
		web.Render(w, r, http.StatusInternalServerError, ProfilePage(u, "Gagal menghapus foto profil.", ""))
		return
	}
	web.Redirect(w, r, "/profile?flash=avatar_removed")
}

func (h *Handler) serveAvatar(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if p == nil || (p.UserID != id && !p.IsAdmin()) {
		http.Error(w, "403: Akses Ditolak", http.StatusForbidden)
		return
	}
	f, key, err := h.svc.OpenAvatar(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()

	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if v := r.URL.Query().Get("v"); v != "" && v == web.AvatarVersion(key) {
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "private, no-cache")
	}
	_, _ = io.Copy(w, f)
}

func (h *Handler) updateProfile(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		u, _ := h.svc.GetByID(r.Context(), p.UserID)
		web.Render(w, r, http.StatusBadRequest, ProfilePage(u, "Permintaan tidak valid.", ""))
		return
	}

	fullName := r.FormValue("full_name")
	phone := r.FormValue("phone")
	orgName := r.FormValue("organization_name")

	if err := h.svc.UpdateOwnProfile(r.Context(), p.UserID, fullName, phone, orgName, web.ClientIP(r)); err != nil {
		u, _ := h.svc.GetByID(r.Context(), p.UserID)
		u.FullName = fullName
		u.Phone = phone
		u.OrganizationName = orgName
		status := http.StatusUnprocessableEntity
		if !errors.Is(err, ErrValidation) {
			slog.Error("update profile failed", "user_id", p.UserID, "error", err)
			status = http.StatusInternalServerError
		}
		web.Render(w, r, status, ProfilePage(u, web.SafeErrorMessage(status, err), ""))
		return
	}

	web.Redirect(w, r, "/profile?flash=updated")
}

func (h *Handler) listAdmin(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	f := ListFilter{
		Search:   strings.TrimSpace(r.URL.Query().Get("q")),
		Category: strings.TrimSpace(r.URL.Query().Get("category")),
		Status:   strings.TrimSpace(r.URL.Query().Get("status")),
		Page:     page,
		PageSize: 20,
	}
	if f.Category == "" {
		f.Category = "all"
	}
	if f.Status == "" {
		f.Status = "all"
	}

	items, total, err := h.svc.List(r.Context(), f)
	if err != nil {
		slog.Error("list users failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat daftar pengguna.", "/dashboard"))
		return
	}

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "created":
		flash = "Akun internal berhasil dibuat dengan kewajiban ganti kata sandi saat login pertama."
	case "updated":
		flash = "Data dan role pengguna berhasil diperbarui."
	case "status":
		flash = "Status akun pengguna berhasil diperbarui."
	case "reset":
		flash = "Kata sandi sementara berhasil diatur dan seluruh sesi aktif pengguna telah dicabut."
	case "mfa_reset":
		flash = "MFA pengguna berhasil direset dan seluruh sesi aktifnya telah dicabut."
	}

	vm := AdminListVM{
		Items:  items,
		Filter: f,
		Total:  total,
		Flash:  flash,
	}
	if web.IsHTMX(r) {
		web.Render(w, r, http.StatusOK, UsersTablePartial(vm))
		return
	}
	web.Render(w, r, http.StatusOK, AdminUsersPage(vm))
}

func (h *Handler) showCreateForm(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	roles, err := h.availableRoles(r, p.HasRole(web.RoleSuperAdmin))
	if err != nil {
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat daftar role.", "/admin/users"))
		return
	}
	web.Render(w, r, http.StatusOK, CreateInternalUserPage(CreateInternalInput{OrganizationName: "PT Inpartner Optima Integra"}, roles, ""))
}

func (h *Handler) createInternal(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	actorIsSuper := p.HasRole(web.RoleSuperAdmin)
	roles, _ := h.availableRoles(r, actorIsSuper)

	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, CreateInternalUserPage(CreateInternalInput{}, roles, "Permintaan tidak valid."))
		return
	}

	in := CreateInternalInput{
		Email:            r.FormValue("email"),
		FullName:         r.FormValue("full_name"),
		Phone:            r.FormValue("phone"),
		OrganizationName: r.FormValue("organization_name"),
		TempPassword:     r.FormValue("temp_password"),
		Roles:            r.Form["roles"],
		ActorPassword:    r.FormValue("actor_password"),
	}

	if _, err := h.svc.CreateInternal(r.Context(), p.UserID, actorIsSuper, in, web.ClientIP(r)); err != nil {
		status := mapUserErrorStatus(err)
		in.TempPassword = ""
		web.Render(w, r, status, CreateInternalUserPage(in, roles, web.SafeErrorMessage(status, err)))
		return
	}

	web.Redirect(w, r, "/admin/users?flash=created")
}

func (h *Handler) showEditForm(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	targetID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || targetID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID pengguna tidak valid.", "/admin/users"))
		return
	}

	u, err := h.svc.GetByID(r.Context(), targetID)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrUserNotFound) {
			status = http.StatusNotFound
		}
		web.Render(w, r, status, web.ErrorPage("Pengguna Tidak Ditemukan", web.SafeErrorMessage(status, err), "/admin/users"))
		return
	}

	if slices.Contains(u.Roles, web.RoleSuperAdmin) && !p.HasRole(web.RoleSuperAdmin) {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", ErrForbiddenEscalation.Error(), "/admin/users"))
		return
	}

	roles, err := h.availableRoles(r, p.HasRole(web.RoleSuperAdmin))
	if err != nil {
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat role.", "/admin/users"))
		return
	}

	web.Render(w, r, http.StatusOK, EditUserPage(u, roles, "", ""))
}

func (h *Handler) updateUser(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	actorIsSuper := p.HasRole(web.RoleSuperAdmin)
	targetID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || targetID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID pengguna tidak valid.", "/admin/users"))
		return
	}

	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Format formulir tidak valid.", "/admin/users"))
		return
	}

	in := UpdateInput{
		FullName:         r.FormValue("full_name"),
		Phone:            r.FormValue("phone"),
		OrganizationName: r.FormValue("organization_name"),
		Roles:            r.Form["roles"],
		ActorPassword:    r.FormValue("actor_password"),
	}

	if err := h.svc.UpdateByAdmin(r.Context(), p.UserID, actorIsSuper, targetID, in, web.ClientIP(r)); err != nil {
		u, getErr := h.svc.GetByID(r.Context(), targetID)
		if getErr != nil {
			web.Render(w, r, mapUserErrorStatus(getErr), web.ErrorPage("Pengguna Tidak Ditemukan", getErr.Error(), "/admin/users"))
			return
		}
		u.FullName = in.FullName
		u.Phone = in.Phone
		u.OrganizationName = in.OrganizationName
		u.Roles = in.Roles
		roles, _ := h.availableRoles(r, actorIsSuper)
		web.Render(w, r, mapUserErrorStatus(err), EditUserPage(u, roles, web.SafeErrorMessage(mapUserErrorStatus(err), err), ""))
		return
	}

	web.Redirect(w, r, "/admin/users?flash=updated")
}

func (h *Handler) updateStatus(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	targetID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || targetID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID pengguna tidak valid.", "/admin/users"))
		return
	}
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Format formulir tidak valid.", "/admin/users"))
		return
	}

	newStatus := r.FormValue("status")
	if err := h.svc.UpdateStatus(r.Context(), p.UserID, p.HasRole(web.RoleSuperAdmin), targetID, newStatus, web.ClientIP(r)); err != nil {
		status := mapUserErrorStatus(err)
		if web.IsHTMX(r) {
			h.renderTableError(w, r, status, web.SafeErrorMessage(status, err))
			return
		}
		web.Render(w, r, status, web.ErrorPage("Gagal Mengubah Status Pengguna", web.SafeErrorMessage(status, err), "/admin/users"))
		return
	}

	if web.IsHTMX(r) {
		h.renderTableSuccess(w, r, "Status akun berhasil diperbarui.")
		return
	}
	web.Redirect(w, r, "/admin/users?flash=status")
}

func (h *Handler) resetPassword(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	targetID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || targetID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID pengguna tidak valid.", "/admin/users"))
		return
	}
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Format formulir tidak valid.", "/admin/users"))
		return
	}

	tempPass := r.FormValue("temp_password")
	if err := h.svc.ResetPasswordByAdmin(r.Context(), p.UserID, p.HasRole(web.RoleSuperAdmin), targetID, tempPass, web.ClientIP(r), r.FormValue("actor_password")); err != nil {
		u, getErr := h.svc.GetByID(r.Context(), targetID)
		if getErr != nil {
			web.Render(w, r, mapUserErrorStatus(getErr), web.ErrorPage("Pengguna Tidak Ditemukan", getErr.Error(), "/admin/users"))
			return
		}
		roles, _ := h.availableRoles(r, p.HasRole(web.RoleSuperAdmin))
		web.Render(w, r, mapUserErrorStatus(err), EditUserPage(u, roles, web.SafeErrorMessage(mapUserErrorStatus(err), err), ""))
		return
	}

	web.Redirect(w, r, "/admin/users?flash=reset")
}

func (h *Handler) resetMFA(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	targetID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || targetID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID pengguna tidak valid.", "/admin/users"))
		return
	}
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Format formulir tidak valid.", "/admin/users"))
		return
	}

	if err := h.svc.ResetMFAByAdmin(r.Context(), p.UserID, p.HasRole(web.RoleSuperAdmin), targetID, web.ClientIP(r), r.FormValue("actor_password")); err != nil {
		u, getErr := h.svc.GetByID(r.Context(), targetID)
		if getErr != nil {
			web.Render(w, r, mapUserErrorStatus(getErr), web.ErrorPage("Pengguna Tidak Ditemukan", getErr.Error(), "/admin/users"))
			return
		}
		roles, _ := h.availableRoles(r, p.HasRole(web.RoleSuperAdmin))
		web.Render(w, r, mapUserErrorStatus(err), EditUserPage(u, roles, web.SafeErrorMessage(mapUserErrorStatus(err), err), ""))
		return
	}

	web.Redirect(w, r, "/admin/users?flash=mfa_reset")
}

func (h *Handler) availableRoles(r *http.Request, includeSuperAdmin bool) ([]role.Role, error) {
	all, err := h.roleSvc.ListAll(r.Context())
	if err != nil {
		return nil, err
	}
	if includeSuperAdmin {
		return all, nil
	}
	filtered := make([]role.Role, 0, len(all))
	for _, item := range all {
		if item.Code != web.RoleSuperAdmin {
			filtered = append(filtered, item)
		}
	}
	return filtered, nil
}

func (h *Handler) renderTableSuccess(w http.ResponseWriter, r *http.Request, flash string) {
	f := ListFilter{
		Search:   r.FormValue("q"),
		Category: r.FormValue("current_category"),
		Status:   r.FormValue("current_status"),
		Page:     1,
		PageSize: 20,
	}
	items, total, err := h.svc.List(r.Context(), f)
	if err != nil {
		http.Error(w, "gagal memuat ulang pengguna", http.StatusInternalServerError)
		return
	}
	web.Render(w, r, http.StatusOK, UsersTablePartial(AdminListVM{
		Items:  items,
		Filter: f,
		Total:  total,
		Flash:  flash,
	}))
}

func (h *Handler) renderTableError(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	f := ListFilter{
		Search:   r.FormValue("q"),
		Category: r.FormValue("current_category"),
		Status:   r.FormValue("current_status"),
		Page:     1,
		PageSize: 20,
	}
	items, total, err := h.svc.List(r.Context(), f)
	if err != nil {
		http.Error(w, errMsg, status)
		return
	}
	web.Render(w, r, status, UsersTablePartial(AdminListVM{
		Items:    items,
		Filter:   f,
		Total:    total,
		ErrorMsg: errMsg,
	}))
}

func mapUserErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrForbiddenEscalation):
		return http.StatusForbidden
	case errors.Is(err, ErrUserNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrEmailTaken):
		return http.StatusConflict
	case errors.Is(err, ErrValidation), errors.Is(err, ErrCannotSuspendSelf), errors.Is(err, ErrLastSuperAdmin),
		errors.Is(err, role.ErrEmptyRoles), errors.Is(err, role.ErrInvalidRole), errors.Is(err, role.ErrLastSuperAdmin):
		return http.StatusUnprocessableEntity
	case errors.Is(err, role.ErrSuperAdminRequired):
		return http.StatusForbidden
	default:
		return http.StatusInternalServerError
	}
}
