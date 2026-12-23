package auth

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// The sign-in page fills the screen on its own: no site header or footer,
// but always a way back to the homepage.
func TestLoginPageHasNoSiteChrome(t *testing.T) {
	var buf bytes.Buffer
	if err := LoginPage("", "", "", "").Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, banned := range []string{"<header", "<footer", "mobile-nav-drawer"} {
		if strings.Contains(html, banned) {
			t.Errorf("login page must not contain %q", banned)
		}
	}
	for _, want := range []string{`href="/"`, `href="/register"`, `action="/login"`} {
		if !strings.Contains(html, want) {
			t.Errorf("login page missing %q", want)
		}
	}
}
