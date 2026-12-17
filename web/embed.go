package webassets

import "embed"

// StaticFS embeds locally compiled CSS, vendored HTMX JS, and static assets.
//
//go:embed static
var StaticFS embed.FS
