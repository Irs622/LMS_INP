package user

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"inpartner-lms/internal/role"
	"inpartner-lms/internal/web"
)

func TestCheckProfileLengthsBoundaries(t *testing.T) {
	if err := checkProfileLengths(strings.Repeat("a", 150), strings.Repeat("0", 32), strings.Repeat("b", 200)); err != nil {
		t.Errorf("at limits: err = %v, want nil", err)
	}
	for name, args := range map[string][3]string{
		"name":  {strings.Repeat("a", 151), "", ""},
		"phone": {"Budi", strings.Repeat("0", 33), ""},
		"org":   {"Budi", "", strings.Repeat("b", 201)},
	} {
		if err := checkProfileLengths(args[0], args[1], args[2]); !errors.Is(err, ErrValidation) {
			t.Errorf("overlong %s: err = %v, want ErrValidation", name, err)
		}
	}
}

// Validation and the Super Admin escalation guard run before hashing or any
// database access, so a nil pool/role service is safe here.
func TestCreateInternalValidationAndEscalationBeforeDB(t *testing.T) {
	svc := NewService(nil, nil)
	ctx := context.Background()
	valid := CreateInternalInput{
		Email: "baru@example.com", FullName: "Pengguna Baru",
		TempPassword: "password123", Roles: []string{web.RoleLearner},
	}

	invalid := map[string]func(*CreateInternalInput){
		"empty name":     func(in *CreateInternalInput) { in.FullName = " " },
		"bad email":      func(in *CreateInternalInput) { in.Email = "bukan-email" },
		"overlong phone": func(in *CreateInternalInput) { in.Phone = strings.Repeat("0", 33) },
		"short password": func(in *CreateInternalInput) { in.TempPassword = "pendek" },
		"long password":  func(in *CreateInternalInput) { in.TempPassword = strings.Repeat("p", 129) },
		"no roles":       func(in *CreateInternalInput) { in.Roles = nil },
		"overlong org":   func(in *CreateInternalInput) { in.OrganizationName = strings.Repeat("o", 201) },
	}
	for name, mutate := range invalid {
		in := valid
		mutate(&in)
		if _, err := svc.CreateInternal(ctx, 1, true, in, "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: err = %v, want ErrValidation", name, err)
		}
	}

	// Only a Super Admin may create another Super Admin.
	in := valid
	in.Roles = []string{web.RoleSuperAdmin}
	if _, err := svc.CreateInternal(ctx, 1, false, in, "127.0.0.1"); !errors.Is(err, ErrForbiddenEscalation) {
		t.Errorf("create super admin as learning admin: err = %v, want ErrForbiddenEscalation", err)
	}
}

func TestUpdateStatusValidationBeforeDB(t *testing.T) {
	svc := NewService(nil, nil)
	ctx := context.Background()
	for _, status := range []string{"deleted", "", "ACTIVE"} {
		if err := svc.UpdateStatus(ctx, 1, true, 2, status, "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Errorf("UpdateStatus(%q): err = %v, want ErrValidation", status, err)
		}
	}
	// Nobody may deactivate/suspend their own account.
	for _, status := range []string{"inactive", "suspended"} {
		if err := svc.UpdateStatus(ctx, 7, true, 7, status, "127.0.0.1"); !errors.Is(err, ErrCannotSuspendSelf) {
			t.Errorf("UpdateStatus self %q: err = %v, want ErrCannotSuspendSelf", status, err)
		}
	}
}

func TestUpdateByAdminAndResetPasswordValidationBeforeDB(t *testing.T) {
	svc := NewService(nil, nil)
	ctx := context.Background()
	if err := svc.UpdateByAdmin(ctx, 1, true, 2, UpdateInput{FullName: " ", Roles: []string{web.RoleLearner}}, "127.0.0.1"); !errors.Is(err, ErrValidation) {
		t.Errorf("UpdateByAdmin empty name: err = %v, want ErrValidation", err)
	}
	if err := svc.UpdateByAdmin(ctx, 1, true, 2, UpdateInput{FullName: "Budi"}, "127.0.0.1"); !errors.Is(err, ErrValidation) {
		t.Errorf("UpdateByAdmin no roles: err = %v, want ErrValidation", err)
	}
	if err := svc.ResetPasswordByAdmin(ctx, 1, true, 2, "pendek", "127.0.0.1", ""); !errors.Is(err, ErrValidation) {
		t.Errorf("ResetPasswordByAdmin short: err = %v, want ErrValidation", err)
	}
	if err := svc.UpdateOwnProfile(ctx, 2, " ", "", "", "127.0.0.1"); !errors.Is(err, ErrValidation) {
		t.Errorf("UpdateOwnProfile empty name: err = %v, want ErrValidation", err)
	}
}

func TestMapUserErrorStatus(t *testing.T) {
	cases := map[error]int{
		ErrForbiddenEscalation:     http.StatusForbidden,
		role.ErrSuperAdminRequired: http.StatusForbidden,
		ErrUserNotFound:            http.StatusNotFound,
		ErrEmailTaken:              http.StatusConflict,
		ErrValidation:              http.StatusUnprocessableEntity,
		ErrCannotSuspendSelf:       http.StatusUnprocessableEntity,
		ErrLastSuperAdmin:          http.StatusUnprocessableEntity,
		role.ErrEmptyRoles:         http.StatusUnprocessableEntity,
		role.ErrInvalidRole:        http.StatusUnprocessableEntity,
		role.ErrLastSuperAdmin:     http.StatusUnprocessableEntity,
		errors.New("boom"):         http.StatusInternalServerError,
	}
	for err, want := range cases {
		if got := mapUserErrorStatus(err); got != want {
			t.Errorf("mapUserErrorStatus(%v) = %d, want %d", err, got, want)
		}
	}
}
