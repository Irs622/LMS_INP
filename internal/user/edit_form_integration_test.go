package user

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"inpartner-lms/internal/role"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// A refused edit shows the form again with the roles the admin just picked,
// not the stored ones, so nothing has to be ticked twice.
func TestUpdateUser_RefusedEditKeepsRoleChoices(t *testing.T) {
	pool, ctx, actor, target := setupTwoSuperAdmins(t)
	roleSvc := role.NewService(pool)
	h := NewHandler(NewService(pool, roleSvc), roleSvc)
	r := chi.NewRouter()
	r.Post("/admin/users/{id}", h.updateUser)

	form := url.Values{"full_name": {"Nama Uji"}, "roles": {web.RoleInstructor, web.RoleLearner}} // no actor password
	req := httptest.NewRequest(http.MethodPost, "/admin/users/"+strconv.FormatInt(target, 10), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(web.WithPrincipal(ctx, &web.Principal{UserID: actor, Status: "active", Roles: []string{web.RoleSuperAdmin}}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	for code, want := range map[string]bool{
		web.RoleInstructor: true, web.RoleLearner: true, web.RoleSuperAdmin: false, web.RoleLearningAdmin: false,
	} {
		if got := strings.Contains(rec.Body.String(), `value="`+code+`" checked`); got != want {
			t.Errorf("role %s ticked = %v, want %v", code, got, want)
		}
	}
	u, err := NewService(pool, roleSvc).GetByID(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Roles) != 1 || u.Roles[0] != web.RoleSuperAdmin {
		t.Errorf("stored roles = %v, want them unchanged", u.Roles)
	}
}
