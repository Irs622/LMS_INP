package module

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Validation runs before any database access, so a nil pool proves invalid
// input is rejected without touching PostgreSQL.
func TestCreateUpdateValidationBeforeDB(t *testing.T) {
	svc := NewService(nil, nil)
	ctx := context.Background()

	for name, title := range map[string]string{
		"empty":          "",
		"only spaces":    "   ",
		"overlong title": strings.Repeat("a", 201),
	} {
		if _, err := svc.Create(ctx, 1, 1, title, "", 1, true, "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Errorf("Create %s: err = %v, want ErrValidation", name, err)
		}
		if err := svc.Update(ctx, 1, 1, title, "", 1, true, "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Errorf("Update %s: err = %v, want ErrValidation", name, err)
		}
	}

	if _, err := svc.Create(ctx, 1, 1, "Modul", strings.Repeat("d", 5001), 1, true, "127.0.0.1"); !errors.Is(err, ErrValidation) {
		t.Errorf("Create overlong description: err = %v, want ErrValidation", err)
	}
	// Boundary values are accepted by validation (they would only fail later
	// at the nil pool, so check the length helper directly).
	if err := checkModuleLengths(strings.Repeat("a", 200), strings.Repeat("d", 5000)); err != nil {
		t.Errorf("checkModuleLengths at limits: err = %v, want nil", err)
	}
	if err := checkModuleLengths(strings.Repeat("a", 201), ""); !errors.Is(err, ErrValidation) {
		t.Errorf("checkModuleLengths title 201: err = %v, want ErrValidation", err)
	}
	// Description length is measured after trimming.
	if err := checkModuleLengths("Modul", "  "+strings.Repeat("d", 5000)+"  "); err != nil {
		t.Errorf("checkModuleLengths padded description: err = %v, want nil", err)
	}

	// Update rejects a non-positive sort order (Create defaults it to 1,
	// covered by the integration test).
	for _, order := range []int{0, -1} {
		if err := svc.Update(ctx, 1, 1, "Modul", "", order, true, "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Errorf("Update sortOrder %d: err = %v, want ErrValidation", order, err)
		}
	}
}

func TestMapErrorStatus(t *testing.T) {
	cases := map[error]int{
		ErrNotFound:        http.StatusNotFound,
		ErrInUse:           http.StatusConflict,
		ErrValidation:      http.StatusUnprocessableEntity,
		errors.New("boom"): http.StatusInternalServerError,
		nil:                http.StatusInternalServerError,
	}
	for err, want := range cases {
		if got := mapErrorStatus(err); got != want {
			t.Errorf("mapErrorStatus(%v) = %d, want %d", err, got, want)
		}
	}
	if got := mapErrorStatus(fmt.Errorf("create: %w", ErrValidation)); got != http.StatusUnprocessableEntity {
		t.Errorf("wrapped ErrValidation = %d, want 422", got)
	}
}
