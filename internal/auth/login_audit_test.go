package auth

import (
	"fmt"
	"testing"
	"time"
)

func TestShouldAuditLoginFailureDedupAndCap(t *testing.T) {
	svc := &Service{}
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	if !svc.shouldAuditLoginFailure("unknown_email:203.0.113.1", base) {
		t.Fatal("first failure must be audited")
	}
	if svc.shouldAuditLoginFailure("unknown_email:203.0.113.1", base.Add(30*time.Second)) {
		t.Fatal("duplicate failure within window must be suppressed")
	}
	if !svc.shouldAuditLoginFailure("unknown_email:203.0.113.2", base.Add(30*time.Second)) {
		t.Fatal("different IP must still be audited")
	}
	if !svc.shouldAuditLoginFailure("unknown_email:203.0.113.1", base.Add(loginFailAuditWindow)) {
		t.Fatal("failure after window must be audited again")
	}

	// Verify bounded map under distributed flood.
	for i := 0; i < maxLoginFailAuditKey+100; i++ {
		svc.shouldAuditLoginFailure(fmt.Sprintf("unknown_email:198.51.100.%d", i), base.Add(2*loginFailAuditWindow))
	}
	if len(svc.loginFailAudit) > maxLoginFailAuditKey {
		t.Fatalf("loginFailAudit exceeded cap: %d > %d", len(svc.loginFailAudit), maxLoginFailAuditKey)
	}
}
