package auth

import "testing"

func TestSanitizeNextPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"/dashboard", "/dashboard"},
		{"/courses?q=ai&page=2", "/courses?q=ai&page=2"},
		{"/learn/courses/7/lessons/12", "/learn/courses/7/lessons/12"},
		{"https://evil.com/phish", ""},
		{"//evil.com/phish", ""},
		{"/\\evil.com", ""},
		{"/courses\r\nSet-Cookie: a=b", ""},
		{"/login", ""},
		{"/logout", ""},
		{"/register", ""},
		{"/login?notice=logout", ""},
		{"/api/v1/admin/enrollments", ""},
		{"/admin/reports/enrollments/export", ""},
		{"/certificates/12/download", ""},
		{"/materials/5/view", ""},
	}
	for _, tc := range cases {
		if got := sanitizeNextPath(tc.in); got != tc.want {
			t.Errorf("sanitizeNextPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
