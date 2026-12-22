package web

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/go-chi/chi/v5/middleware"
)

// TrustedRealIP updates r.RemoteAddr from X-Real-IP or X-Forwarded-For only when the immediate peer is in trusted.
func TrustedRealIP(trusted []netip.Prefix) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(trusted) > 0 {
				peerAddr, ok := parseAddrFromRemote(r.RemoteAddr)
				if ok && isTrustedAddr(peerAddr, trusted) {
					if clientIP, found := extractForwardedClientIP(r, trusted); found {
						r.RemoteAddr = clientIP.String()
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func parseAddrFromRemote(remoteAddr string) (netip.Addr, bool) {
	raw := strings.TrimSpace(remoteAddr)
	if raw == "" {
		return netip.Addr{}, false
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func isTrustedAddr(addr netip.Addr, trusted []netip.Prefix) bool {
	for _, pfx := range trusted {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func extractForwardedClientIP(r *http.Request, trusted []netip.Prefix) (netip.Addr, bool) {
	if xRealIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); xRealIP != "" {
		if addr, err := netip.ParseAddr(xRealIP); err == nil {
			return addr.Unmap(), true
		}
	}

	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		return netip.Addr{}, false
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		candidate := strings.TrimSpace(parts[i])
		if candidate == "" {
			continue
		}
		addr, err := netip.ParseAddr(candidate)
		if err != nil {
			return netip.Addr{}, false
		}
		addr = addr.Unmap()
		if isTrustedAddr(addr, trusted) {
			continue
		}
		return addr, true
	}
	return netip.Addr{}, false
}

// RequestLogger emits structured request logs using slog.
func RequestLogger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)

			status := ww.Status()
			if status == 0 {
				status = http.StatusOK
			}

			logger.Info("http_request",
				"request_id", middleware.GetReqID(r.Context()),
				"method", r.Method,
				"path", RedactSensitivePath(r.URL.Path),
				"status", status,
				"bytes", ww.BytesWritten(),
				"duration_ms", time.Since(start).Milliseconds(),
				"remote_addr", r.RemoteAddr,
			)
		})
	}
}

// RedactSensitivePath masks bearer-like path segments (certificate
// verification tokens) so they never land in request logs.
func RedactSensitivePath(path string) string {
	for _, prefix := range []string{"/verify/", "/api/v1/certificates/verify/"} {
		if strings.HasPrefix(path, prefix) && len(path) > len(prefix) {
			return prefix + "[redacted]"
		}
	}
	return path
}

// RequestTimeout applies transferTimeout to multipart uploads and file downloads, and defaultTimeout otherwise.
func RequestTimeout(defaultTimeout, transferTimeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			timeout := defaultTimeout
			if isFileTransferRequest(r) {
				timeout = transferTimeout
			}
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func isFileTransferRequest(r *http.Request) bool {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		return true
	}
	if r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/download") || strings.HasSuffix(r.URL.Path, "/view") || strings.HasSuffix(r.URL.Path, "/thumbnail")) {
		return true
	}
	return false
}

// TrackCurrentPath stores r.URL.Path in the request context for active
// navigation highlighting, plus the sidebar-collapsed cookie so the
// workspace shell renders in its persisted state without a JS flash.
func TrackCurrentPath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := WithCurrentPath(r.Context(), r.URL.Path)
		if cookie, err := r.Cookie(SidebarCollapsedCookie); err == nil {
			ctx = WithSidebarCollapsed(ctx, cookie.Value == "1")
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// SecurityHeaders applies baseline HTTP security headers to all responses.
func SecurityHeaders(isProd bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			referrerPolicy := "strict-origin-when-cross-origin"
			if isCertificateVerifyPath(r.URL.Path) {
				// Prevent verification tokens in /verify/{token} from leaking
				// via the Referer header into /static/ or external access logs.
				referrerPolicy = "no-referrer"
			}
			h.Set("Referrer-Policy", referrerPolicy)
			h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			h.Set("Cross-Origin-Resource-Policy", "same-origin")
			h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; object-src 'none'; frame-src 'self' https://www.youtube.com https://www.youtube-nocookie.com https://player.vimeo.com; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
			if isProd {
				h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			next.ServeHTTP(w, r)
		})
	}
}

func isCertificateVerifyPath(path string) bool {
	return path == "/verify" ||
		strings.HasPrefix(path, "/verify/") ||
		path == "/api/v1/certificates/verify" ||
		strings.HasPrefix(path, "/api/v1/certificates/verify/")
}

// IsCrossSiteFetch reports whether a modern browser explicitly marked the
// request as originating from a different site via Sec-Fetch-Site.
// Absent headers (non-browser clients), same-origin, same-site, and none
// (direct navigation) are allowed.
func IsCrossSiteFetch(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site")
}

// Render writes a Templ component with explicit HTTP status and UTF-8 HTML content type.
func Render(w http.ResponseWriter, r *http.Request, status int, c templ.Component) {
	// Render into a buffer first: writing the status before rendering would
	// send partial HTML with a success status if the component fails midway.
	var buf bytes.Buffer
	if err := c.Render(r.Context(), &buf); err != nil {
		slog.Error("render templ component failed", "path", RedactSensitivePath(r.URL.Path), "error", err)
		http.Error(w, "500: Kesalahan Sistem", http.StatusInternalServerError)
		return
	}
	// The same URL renders a fragment for HTMX and a full page for
	// plain/history-restore requests; caches must key on both headers.
	if PrincipalFromContext(r.Context()) != nil {
		// Authenticated HTML must never be stored: browser history /
		// bfcache on a shared computer would otherwise resurrect it
		// after logout (the HTMX history cache is disabled client-side
		// for the same reason).
		w.Header().Set("Cache-Control", "private, no-store")
	}
	w.Header().Add("Vary", "HX-Request")
	w.Header().Add("Vary", "HX-History-Restore-Request")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := buf.WriteTo(w); err != nil {
		slog.Error("write rendered response failed", "path", RedactSensitivePath(r.URL.Path), "error", err)
	}
}

// SafeErrorMessage returns the message that may be shown to the user
// for err at the given HTTP status. Domain (4xx) errors keep their
// crafted message; internal (5xx) errors are logged with full detail
// and shown generically so database/driver internals (constraint
// names, SQL fragments, file paths) never reach the browser.
func SafeErrorMessage(status int, err error) string {
	if err == nil {
		return ""
	}
	if status >= 500 {
		slog.Error("internal handler error", "status", status, "error", err)
		return "Terjadi kesalahan sistem. Silakan coba lagi."
	}
	return err.Error()
}
