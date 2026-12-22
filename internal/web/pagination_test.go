package web

import (
	"net/url"
	"strings"
	"testing"
)

func TestPageURLEscapesQueryValues(t *testing.T) {
	got := PageURL("/admin/users", 2, "q", "a b&c=dé", "status", "active")
	if strings.Contains(got, "a b") || strings.Contains(got, "&c=") {
		t.Fatalf("unescaped value leaked into URL: %s", got)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse %s: %v", got, err)
	}
	q := u.Query()
	if q.Get("q") != "a b&c=dé" || q.Get("status") != "active" || q.Get("page") != "2" {
		t.Errorf("round-trip mismatch: %s -> %v", got, q)
	}
	// Parameter order is stable for link/test comparisons.
	if !strings.HasPrefix(got, "/admin/users?q=") || !strings.HasSuffix(got, "&page=2") {
		t.Errorf("unexpected parameter order: %s", got)
	}
}

func TestClampPage(t *testing.T) {
	if got := ClampPage(0); got != 1 {
		t.Fatalf("ClampPage(0) = %d, want 1", got)
	}
	if got := ClampPage(-5); got != 1 {
		t.Fatalf("ClampPage(-5) = %d, want 1", got)
	}
	if got := ClampPage(42); got != 42 {
		t.Fatalf("ClampPage(42) = %d, want 42", got)
	}
	if got := ClampPage(MaxPage + 999999); got != MaxPage {
		t.Fatalf("ClampPage(overflow) = %d, want %d", got, MaxPage)
	}
}
