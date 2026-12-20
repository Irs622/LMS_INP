package validate

import "testing"

func TestEmail(t *testing.T) {
	valid := map[string]string{
		"User@Example.COM":       "user@example.com",
		"  a.b+c@sub.domain.id ": "a.b+c@sub.domain.id",
	}
	for in, want := range valid {
		got, err := Email(in)
		if err != nil || got != want {
			t.Fatalf("Email(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	invalid := []string{"", "Nama <a@b.c>", "<a@b.c>", "a@b", "a b@c.d", "a@@b.c", "@b.c", "a@.c"}
	for _, in := range invalid {
		if _, err := Email(in); err == nil {
			t.Fatalf("Email(%q) unexpectedly accepted", in)
		}
	}
}

func TestLikePatternEscapesWildcards(t *testing.T) {
	cases := map[string]string{
		"":          "",
		"  ":        "",
		"Budi":      "%budi%",
		"100%":      `%100\%%`,
		"a_b":       `%a\_b%`,
		`a\b%c_d`:   `%a\\b\%c\_d%`,
		"  Kursus ": "%kursus%",
	}
	for in, want := range cases {
		if got := LikePattern(in); got != want {
			t.Fatalf("LikePattern(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOptionalID(t *testing.T) {
	if id, err := OptionalID(""); id != nil || err != nil {
		t.Fatalf("OptionalID(empty) = %v, %v; want nil, nil", id, err)
	}
	if id, err := OptionalID(" 42 "); err != nil || id == nil || *id != 42 {
		t.Fatalf("OptionalID(42) = %v, %v", id, err)
	}
	for _, in := range []string{"abc", "0", "-3", "1.5", "1e3"} {
		if _, err := OptionalID(in); err == nil {
			t.Fatalf("OptionalID(%q) unexpectedly accepted", in)
		}
	}
}

func TestMaxLen(t *testing.T) {
	if err := MaxLen("nama", "abc", 3); err != nil {
		t.Fatalf("MaxLen within limit: %v", err)
	}
	if err := MaxLen("nama", "abcd", 3); err == nil {
		t.Fatal("MaxLen over limit unexpectedly accepted")
	}
	if err := MaxLen("nama", "ééé", 3); err != nil {
		t.Fatalf("MaxLen counts runes, not bytes: %v", err)
	}
}
