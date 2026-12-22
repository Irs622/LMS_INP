package audit

import "testing"

func TestSanitizeMetadataRedactsUnsafeFilters(t *testing.T) {
	got := SanitizeMetadata(map[string]any{
		"status_filter": "pending",
		"action_filter": "auth.login_failed",
		"entity_filter": "free text with spaces & secret!",
		"email":         "secret@example.com",
		"rows":          12,
	})
	if got["status_filter"] != "pending" {
		t.Fatalf("status_filter = %v, want pending", got["status_filter"])
	}
	if got["action_filter"] != "auth.login_failed" {
		t.Fatalf("action_filter = %v, want auth.login_failed", got["action_filter"])
	}
	if got["entity_filter"] != "[redacted]" {
		t.Fatalf("entity_filter = %v, want [redacted]", got["entity_filter"])
	}
	if _, exists := got["email"]; exists {
		t.Fatal("email key should be stripped")
	}
	if got["rows"] != 12 {
		t.Fatalf("rows = %v, want 12", got["rows"])
	}
}
