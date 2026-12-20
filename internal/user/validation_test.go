package user

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Validation happens before any database access, so a nil pool is safe here.
func TestCreateInternalRejectsDisplayNameEmailAndLongName(t *testing.T) {
	svc := NewService(nil, nil)
	_, err := svc.CreateInternal(context.Background(), 1, true, CreateInternalInput{
		Email: "Admin <admin@example.com>", FullName: "Admin",
		TempPassword: "password123", Roles: []string{"learner"},
	}, "127.0.0.1")
	if !errors.Is(err, ErrValidation) {
		t.Errorf("display-name email: err = %v, want ErrValidation", err)
	}
	_, err = svc.CreateInternal(context.Background(), 1, true, CreateInternalInput{
		Email: "admin@example.com", FullName: strings.Repeat("a", 151),
		TempPassword: "password123", Roles: []string{"learner"},
	}, "127.0.0.1")
	if !errors.Is(err, ErrValidation) {
		t.Errorf("overlong name: err = %v, want ErrValidation", err)
	}
}
