package certificate

import (
	"context"
	"testing"
	"time"
)

// Every state lands in exactly one count, and finished or revoked
// certificates are left out. Compared against a first reading because the
// test database may already hold certificates.
func TestPDFQueueStats(t *testing.T) {
	env := setupCertTestEnv(t)
	ctx := context.Background()
	before, err := env.svc.PDFQueueStats(ctx)
	if err != nil {
		t.Fatal(err)
	}

	add := func(status, pdfStatus, set string) {
		_, enrollmentID := env.completedEnrollment(t)
		id := env.insertCertificate(t, enrollmentID, status, pdfStatus)
		if set != "" {
			env.exec(t, `UPDATE certificates SET `+set+` WHERE id = $1`, id)
		}
	}
	add("active", "pending", "issued_at = NOW() - interval '400 days'")                               // due
	add("active", "failed", "pdf_attempt_count = 1, pdf_next_retry_at = NOW() - interval '1 minute'") // due
	add("active", "pending", "pdf_claim_token = 'x', pdf_claimed_at = NOW() - interval '1 hour'")     // due: lease expired
	add("active", "failed", "pdf_attempt_count = 1, pdf_next_retry_at = NOW() + interval '1 hour'")   // waiting: scheduled
	add("active", "pending", "pdf_attempt_count = 5, pdf_claim_token = 'x', pdf_claimed_at = NOW()")  // waiting: last attempt running
	add("active", "failed", "pdf_attempt_count = 5")                                                  // exhausted
	add("active", "generated", "")
	add("revoked", "pending", "")

	after, err := env.svc.PDFQueueStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := [3]int{after.Due - before.Due, after.Waiting - before.Waiting, after.Exhausted - before.Exhausted}; got != [3]int{3, 2, 1} {
		t.Errorf("due, waiting, exhausted = %v, want [3 2 1]", got)
	}
	if day := 24 * time.Hour; after.OldestDue < 399*day {
		t.Errorf("oldest due = %v, want about 400 days", after.OldestDue)
	}
}
