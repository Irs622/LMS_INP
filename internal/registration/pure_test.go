package registration

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Validation runs before password hashing and any database access, so a nil
// pool proves invalid registrations are rejected cheaply and safely.
func TestRegisterExternalValidationBeforeDB(t *testing.T) {
	svc := NewService(nil)
	ctx := context.Background()
	valid := RegisterInput{
		FullName: "Budi Santoso", Email: "budi@example.com",
		Phone: "0811000000", OrganizationName: "PT Contoh",
		Password: "Password123!", PasswordConfirm: "Password123!",
	}

	invalid := map[string]func(*RegisterInput){
		"empty name":         func(in *RegisterInput) { in.FullName = " " },
		"overlong name":      func(in *RegisterInput) { in.FullName = strings.Repeat("a", 151) },
		"bad email":          func(in *RegisterInput) { in.Email = "bukan-email" },
		"empty email":        func(in *RegisterInput) { in.Email = "" },
		"overlong phone":     func(in *RegisterInput) { in.Phone = strings.Repeat("0", 33) },
		"overlong org":       func(in *RegisterInput) { in.OrganizationName = strings.Repeat("o", 201) },
		"overlong notes":     func(in *RegisterInput) { in.ApplicantNotes = strings.Repeat("n", 2001) },
		"short password":     func(in *RegisterInput) { in.Password, in.PasswordConfirm = "pendek", "pendek" },
		"long password":      func(in *RegisterInput) { in.Password = strings.Repeat("p", 129); in.PasswordConfirm = in.Password },
		"password mismatch":  func(in *RegisterInput) { in.PasswordConfirm = "PasswordLain123!" },
		"empty confirmation": func(in *RegisterInput) { in.PasswordConfirm = "" },
	}
	for name, mutate := range invalid {
		in := valid
		mutate(&in)
		if _, err := svc.RegisterExternal(ctx, in, "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: err = %v, want ErrValidation", name, err)
		}
	}
}

// Rejection requires a reason the applicant/admin can audit; approval notes
// are optional but length-capped. Both checks precede database access.
func TestReviewNotesValidationBeforeDB(t *testing.T) {
	svc := NewService(nil)
	ctx := context.Background()

	for _, notes := range []string{"", "   "} {
		if err := svc.Reject(ctx, 1, 2, notes, "127.0.0.1"); !errors.Is(err, ErrReviewNotesRequired) {
			t.Errorf("Reject notes %q: err = %v, want ErrReviewNotesRequired", notes, err)
		}
	}
	if err := svc.Reject(ctx, 1, 2, strings.Repeat("n", 2001), "127.0.0.1"); !errors.Is(err, ErrValidation) {
		t.Errorf("Reject overlong notes: err = %v, want ErrValidation", err)
	}
	if err := svc.Approve(ctx, 1, 2, strings.Repeat("n", 2001), "127.0.0.1"); !errors.Is(err, ErrValidation) {
		t.Errorf("Approve overlong notes: err = %v, want ErrValidation", err)
	}
}
