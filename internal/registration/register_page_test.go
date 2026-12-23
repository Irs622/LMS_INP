package registration

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// The registration page fills the screen on its own: no site header or footer,
// but always a way back to the homepage.
func TestRegisterPageHasNoSiteChrome(t *testing.T) {
	var buf bytes.Buffer
	if err := RegisterPage(RegisterInput{}, "", false).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, banned := range []string{"<header", "<footer", "mobile-nav-drawer"} {
		if strings.Contains(html, banned) {
			t.Errorf("register page must not contain %q", banned)
		}
	}
	for _, want := range []string{`href="/"`, `href="/login"`, `action="/register"`} {
		if !strings.Contains(html, want) {
			t.Errorf("register page missing %q", want)
		}
	}
}
