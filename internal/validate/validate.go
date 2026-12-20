// Package validate holds shared input-validation helpers used across domain
// services and handlers, so rules (email shape, LIKE escaping, length caps,
// optional form IDs) stay identical everywhere instead of drifting per copy.
package validate

import (
	"errors"
	"fmt"
	"net/mail"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ErrInvalid is wrapped by helpers that return a bare validation failure;
// callers usually map it onto their own domain ErrValidation.
var ErrInvalid = errors.New("input tidak valid")

// Email normalizes and validates a bare email address. Display-name forms
// such as "Nama <a@b.c>" are rejected rather than stored verbatim, and the
// domain must contain a dot. The returned address is lowercased.
func Email(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if email == "" || len(email) > 254 || strings.ContainsAny(email, " \t\r\n<>") {
		return "", fmt.Errorf("%w: format email tidak valid", ErrInvalid)
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return "", fmt.Errorf("%w: format email tidak valid", ErrInvalid)
	}
	at := strings.LastIndex(email, "@")
	if at <= 0 || !strings.Contains(email[at+1:], ".") {
		return "", fmt.Errorf("%w: format email tidak valid", ErrInvalid)
	}
	return email, nil
}

// LikePattern builds a case-insensitive substring LIKE pattern with the
// LIKE wildcards in the user input escaped, so searching for "%" or "_"
// matches those characters literally. Pair with the default PostgreSQL
// backslash escape. Empty input returns "" (callers treat it as no filter).
func LikePattern(search string) string {
	trimmed := strings.TrimSpace(search)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.WriteByte('%')
	for _, r := range strings.ToLower(trimmed) {
		if r == '\\' || r == '%' || r == '_' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('%')
	return b.String()
}

// MaxLen reports an error when value exceeds max runes. Field is the
// user-facing field name used in the message.
func MaxLen(field, value string, max int) error {
	if utf8.RuneCountInString(value) > max {
		return fmt.Errorf("%s maksimal %d karakter", field, max)
	}
	return nil
}

// OptionalID parses an optional form ID: empty means "not selected" (nil),
// but a non-empty value that is not a positive integer is a validation
// error instead of silently becoming "not selected".
func OptionalID(raw string) (*int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	id, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || id <= 0 {
		return nil, fmt.Errorf("%w: pilihan tidak valid", ErrInvalid)
	}
	return &id, nil
}
