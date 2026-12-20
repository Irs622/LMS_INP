package role

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

func TestNormalizeAndValidateCodes(t *testing.T) {
	t.Run("deduplicates preserving order", func(t *testing.T) {
		got, err := normalizeAndValidateCodes([]string{
			web.RoleInstructor, web.RoleLearner, web.RoleInstructor, web.RoleSuperAdmin, web.RoleLearner,
		})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		want := []string{web.RoleInstructor, web.RoleLearner, web.RoleSuperAdmin}
		if !slices.Equal(got, want) {
			t.Errorf("codes = %v, want %v", got, want)
		}
	})

	t.Run("all four system roles are valid", func(t *testing.T) {
		got, err := normalizeAndValidateCodes([]string{
			web.RoleSuperAdmin, web.RoleLearningAdmin, web.RoleInstructor, web.RoleLearner,
		})
		if err != nil || len(got) != 4 {
			t.Errorf("codes = %v, err = %v", got, err)
		}
	})

	for name, codes := range map[string][]string{
		"nil":   nil,
		"empty": {},
	} {
		t.Run(name+" is ErrEmptyRoles", func(t *testing.T) {
			if _, err := normalizeAndValidateCodes(codes); !errors.Is(err, ErrEmptyRoles) {
				t.Errorf("err = %v, want ErrEmptyRoles", err)
			}
		})
	}

	// Codes are exact: no case folding, no trimming, no invented roles. A
	// lenient parser here would be a privilege-escalation surface.
	for _, codes := range [][]string{
		{"admin"},
		{"Super_Admin"},
		{" super_admin"},
		{"super_admin "},
		{""},
		{web.RoleLearner, "root"},
	} {
		if _, err := normalizeAndValidateCodes(codes); !errors.Is(err, ErrInvalidRole) {
			t.Errorf("codes %q: err = %v, want ErrInvalidRole", codes, err)
		}
	}
}

// The role list is Super Admin only. With a nil service the handler body
// must never run for anyone else: anonymous and inactive principals are
// redirected to login, other active roles get 403.
func TestListRolesRouteRequiresSuperAdmin(t *testing.T) {
	router := chi.NewRouter()
	NewHandler(nil).RegisterRoutes(router)

	cases := []struct {
		name      string
		principal *web.Principal
		want      int
	}{
		{"anonymous", nil, http.StatusSeeOther},
		{"learner", &web.Principal{UserID: 1, Status: "active", Roles: []string{web.RoleLearner}}, http.StatusForbidden},
		{"instructor", &web.Principal{UserID: 2, Status: "active", Roles: []string{web.RoleInstructor}}, http.StatusForbidden},
		{"learning admin", &web.Principal{UserID: 3, Status: "active", Roles: []string{web.RoleLearningAdmin}}, http.StatusForbidden},
		{"inactive super admin", &web.Principal{UserID: 4, Status: "inactive", Roles: []string{web.RoleSuperAdmin}}, http.StatusSeeOther},
		{"suspended super admin", &web.Principal{UserID: 5, Status: "suspended", Roles: []string{web.RoleSuperAdmin}}, http.StatusSeeOther},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/admin/roles", nil)
			if tc.principal != nil {
				req = req.WithContext(web.WithPrincipal(req.Context(), tc.principal))
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d", rec.Code, tc.want)
			}
			if tc.want == http.StatusSeeOther && rec.Header().Get("Location") != "/login" {
				t.Errorf("Location = %q, want /login", rec.Header().Get("Location"))
			}
		})
	}
}
