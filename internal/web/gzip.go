package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

var gzipWriterPool = sync.Pool{
	New: func() any {
		zw, err := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		if err != nil {
			return gzip.NewWriter(io.Discard)
		}
		return zw
	},
}

// gzipMinBytes is the smallest response worth compressing; below it the
// gzip framing costs as much as it saves.
const gzipMinBytes = 1024

// compressibleContentType reports whether a Content-Type benefits from
// gzip. Images (except SVG), PDFs, and archives are already compressed
// and are streamed untouched.
func compressibleContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	switch {
	case strings.HasPrefix(ct, "text/"):
		return true
	case ct == "application/json", ct == "application/javascript",
		ct == "application/xml", ct == "application/yaml",
		ct == "application/x-yaml", ct == "image/svg+xml":
		return true
	}
	return false
}

// acceptsGzip parses Accept-Encoding with real q-values: an explicit
// gzip entry wins over "*", q=0 (in any spelling: 0, 0.0, 0.000)
// refuses, and any q>0 accepts. The previous substring check treated
// "gzip;q=0.5" as a refusal because it contains "q=0".
func acceptsGzip(r *http.Request) bool {
	gzipQ, starQ := -1.0, -1.0
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name != "gzip" && name != "*" {
			continue
		}
		q := 1.0
		for _, param := range strings.Split(params, ";") {
			key, value, found := strings.Cut(strings.TrimSpace(param), "=")
			if found && strings.EqualFold(strings.TrimSpace(key), "q") {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if err != nil || parsed < 0 || parsed > 1 {
					q = 0 // malformed q: do not compress on a guess
				} else {
					q = parsed
				}
			}
		}
		if name == "gzip" && gzipQ < 0 {
			gzipQ = q
		}
		if name == "*" && starQ < 0 {
			starQ = q
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}

// GzipMiddleware compresses compressible GET responses when the client
// accepts gzip. It buffers the body (page renders are already buffered
// by Render; downloads/PDFs/images are not compressible types and pass
// through streaming) so it can honour the size floor, Content-Encoding
// already set by a handler (pre-gzipped static assets), and no-transform.
func GzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !acceptsGzip(r) ||
			r.Header.Get("Range") != "" ||
			strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Add("Vary", "Accept-Encoding")
		gw := &gzipResponseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(gw, r)
		gw.finish()
	})
}

// gzipMaxBuffer bounds buffering: a compressible body larger than this
// (never a normal page) is flushed uncompressed and streamed from then
// on, so downloads and PDFs never sit whole in memory.
const gzipMaxBuffer = 4 << 20

type gzipResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	passthrough bool
	buf         bytes.Buffer
}

func (g *gzipResponseWriter) WriteHeader(status int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	g.status = status
	if status != http.StatusOK {
		g.flushPassthrough()
	}
}

// flushPassthrough sends the buffered prefix uncompressed and switches
// to direct streaming for the rest of the body.
func (g *gzipResponseWriter) flushPassthrough() {
	if g.passthrough {
		return
	}
	g.passthrough = true
	g.ResponseWriter.WriteHeader(g.status)
	if g.buf.Len() > 0 {
		_, _ = g.ResponseWriter.Write(g.buf.Bytes())
		g.buf.Reset()
	}
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	if g.passthrough {
		return g.ResponseWriter.Write(p)
	}
	// Decide early from the declared type: images/PDFs/downloads stream.
	if ct := g.Header().Get("Content-Type"); ct != "" && !compressibleContentType(ct) {
		g.flushPassthrough()
		return g.ResponseWriter.Write(p)
	}
	n, err := g.buf.Write(p)
	if g.buf.Len() > gzipMaxBuffer {
		g.flushPassthrough()
	}
	return n, err
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (g *gzipResponseWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipResponseWriter) finish() {
	if g.passthrough {
		return
	}
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	body := g.buf.Bytes()
	h := g.Header()
	compress := g.status == http.StatusOK &&
		len(body) >= gzipMinBytes &&
		h.Get("Content-Encoding") == "" &&
		!strings.Contains(strings.ToLower(h.Get("Cache-Control")), "no-transform") &&
		compressibleContentType(contentTypeOf(h, body))
	if !compress {
		g.ResponseWriter.WriteHeader(g.status)
		_, _ = g.ResponseWriter.Write(body)
		return
	}
	var zipped bytes.Buffer
	zw := gzipWriterPool.Get().(*gzip.Writer)
	zw.Reset(&zipped)
	_, writeErr := zw.Write(body)
	closeErr := zw.Close()
	gzipWriterPool.Put(zw)
	if writeErr != nil || closeErr != nil {
		g.ResponseWriter.WriteHeader(g.status)
		_, _ = g.ResponseWriter.Write(body)
		return
	}
	if zipped.Len() >= len(body) {
		g.ResponseWriter.WriteHeader(g.status)
		_, _ = g.ResponseWriter.Write(body)
		return
	}
	h.Set("Content-Encoding", "gzip")
	h.Set("Content-Length", strconv.Itoa(zipped.Len()))
	// The validator must differ per encoding variant.
	if etag := h.Get("ETag"); etag != "" && !strings.HasSuffix(etag, `-gzip"`) {
		h.Set("ETag", strings.TrimSuffix(etag, `"`)+`-gzip"`)
	}
	g.ResponseWriter.WriteHeader(g.status)
	_, _ = g.ResponseWriter.Write(zipped.Bytes())
}

func contentTypeOf(h http.Header, body []byte) string {
	if ct := h.Get("Content-Type"); ct != "" {
		return ct
	}
	return http.DetectContentType(body)
}
