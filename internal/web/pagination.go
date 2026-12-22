package web

import (
	"net/url"
	"strconv"
	"strings"
)

// QueryString builds an escaped query string from ordered key/value pairs
// plus a trailing page parameter. Values containing spaces, &, =, or
// non-ASCII characters are percent-encoded so pagination links preserve the
// exact filter state.
func QueryString(page int, pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2+1)
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, url.QueryEscape(pairs[i])+"="+url.QueryEscape(pairs[i+1]))
	}
	parts = append(parts, "page="+strconv.Itoa(page))
	return strings.Join(parts, "&")
}

// MaxPage bounds OFFSET-based list pagination across admin and catalog services
// so extreme page numbers cannot cause integer overflow or huge full-table skips.
const MaxPage = 1000

// ClampPage restricts page to the valid range [1, MaxPage].
func ClampPage(page int) int {
	if page < 1 {
		return 1
	}
	if page > MaxPage {
		return MaxPage
	}
	return page
}

// PageURL builds path + "?" + QueryString(page, pairs...).
func PageURL(path string, page int, pairs ...string) string {
	return path + "?" + QueryString(page, pairs...)
}
