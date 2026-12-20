package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	webassets "inpartner-lms/web"
)

// staticAsset is one embedded file preloaded at startup. The whole tree
// is ~1.2 MB, so serving from memory with precomputed validators (and a
// pre-gzipped variant for text types) is cheaper than re-reading the
// embed FS and re-compressing on every request.
type staticAsset struct {
	data        []byte
	gzipped     []byte // nil when not compressible or gzip did not shrink it
	contentType string
	etag        string
	etagGzip    string
	version     string // short content hash used by AssetURL (?v=)
}

var (
	staticAssets  = loadStaticAssets()
	assetVersions = buildAssetVersions(staticAssets)
	// Embedded files carry no meaningful mtime; the process start is
	// the honest Last-Modified (a redeploy restarts the process, and
	// the strong ETag remains the primary validator).
	staticModTime = time.Now().UTC().Truncate(time.Second)
)

func loadStaticAssets() map[string]*staticAsset {
	assets := make(map[string]*staticAsset)
	_ = fs.WalkDir(webassets.StaticFS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(webassets.StaticFS, p)
		if readErr != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		ct := mime.TypeByExtension(path.Ext(p))
		if ct == "" {
			ct = http.DetectContentType(data)
		}
		a := &staticAsset{
			data:        data,
			contentType: ct,
			etag:        `"` + hex.EncodeToString(sum[:]) + `"`,
			version:     hex.EncodeToString(sum[:5]),
		}
		a.etagGzip = strings.TrimSuffix(a.etag, `"`) + `-gzip"`
		if compressibleContentType(ct) && len(data) >= gzipMinBytes {
			var buf bytes.Buffer
			if zw, zerr := gzip.NewWriterLevel(&buf, gzip.BestCompression); zerr == nil {
				_, _ = zw.Write(data)
				_ = zw.Close()
				if buf.Len() < len(data) {
					a.gzipped = buf.Bytes()
				}
			}
		}
		assets["/"+p] = a
		return nil
	})
	return assets
}

func buildAssetVersions(assets map[string]*staticAsset) map[string]string {
	versions := make(map[string]string, len(assets))
	for p, a := range assets {
		versions[p] = a.version
	}
	return versions
}

// AssetURL appends a content-hashed query parameter for cache-busting embedded static files.
func AssetURL(assetPath string) string {
	if v, ok := assetVersions[assetPath]; ok && v != "" {
		return assetPath + "?v=" + v
	}
	return assetPath
}

// AbsoluteAssetURL is AssetURL prefixed with the configured public
// base URL for consumers that require absolute URLs (og:image). With
// no base configured it falls back to the root-relative URL.
func AbsoluteAssetURL(ctx context.Context, assetPath string) string {
	if base := BaseURLFromContext(ctx); base != "" {
		return base + AssetURL(assetPath)
	}
	return AssetURL(assetPath)
}

// StaticHandler serves /static/* from the preloaded embed tree.
//
// Caching contract:
//   - ?v=<current content hash> (what AssetURL emits): the URL changes
//     whenever the bytes change, so it is immutable for a year.
//   - Any other URL (stale hash, hand-typed): one hour plus
//     must-revalidate, with ETag/Last-Modified so revalidation is a 304.
//   - Text assets are served pre-gzipped when the client accepts gzip;
//     each encoding has its own ETag and responses Vary on
//     Accept-Encoding.
func StaticHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		a, ok := staticAssets[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", a.contentType)
		h.Add("Vary", "Accept-Encoding")
		if r.URL.Query().Get("v") == a.version {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "public, max-age=3600, must-revalidate")
		}
		body := a.data
		etag := a.etag
		if a.gzipped != nil && acceptsGzip(r) && r.Header.Get("Range") == "" {
			body = a.gzipped
			etag = a.etagGzip
			h.Set("Content-Encoding", "gzip")
		}
		h.Set("ETag", etag)
		// ServeContent answers If-None-Match / If-Modified-Since with
		// 304 and honours Range on the identity variant.
		http.ServeContent(w, r, path.Base(r.URL.Path), staticModTime, bytes.NewReader(body))
	})
}
