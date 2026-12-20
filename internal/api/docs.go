package api

import (
	_ "embed"
	"html/template"
	"net/http"
	"strings"
)

// The OpenAPI document is the contract; it is embedded so the binary is
// self-contained and can be imported into Swagger UI or other tooling.
//
//go:embed openapi.yaml
var openAPISpec []byte

//go:embed assets/docs.css
var docsCSS []byte

//go:embed assets/docs.js
var docsJS []byte

// OpenAPISpec returns the embedded OpenAPI document (used by tests).
func OpenAPISpec() []byte { return openAPISpec }

func (h *Handler) openAPISpec(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(openAPISpec)
}

func (h *Handler) docsAsset(w http.ResponseWriter, r *http.Request) {
	switch r.PathValue("file") {
	case "docs.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(docsCSS)
	case "docs.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(docsJS)
	default:
		writeError(w, http.StatusNotFound, "not_found", "Aset dokumentasi tidak ditemukan.")
	}
}

var docsTemplate = template.Must(template.New("docs").Funcs(template.FuncMap{
	"accessLabel": func(access string) string {
		switch access {
		case "admin":
			return "Admin"
		case "docs":
			return "Admin · Docs"
		default:
			return "Login"
		}
	},
}).Parse(`<!DOCTYPE html>
<html lang="id">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Dokumentasi API Internal — INPARTNER LMS</title>
<link rel="stylesheet" href="/api/docs/assets/docs.css">
</head>
<body>
<header>
  <h1>Dokumentasi API Internal</h1>
  <p>INPARTNER LMS · API read-only <code>/api/v1</code> · kontrak
     <a href="/api/openapi.yaml">OpenAPI 3.0</a> (dapat diimpor ke Swagger UI).
     Autentikasi memakai session login yang sama; endpoint admin hanya untuk
     super admin dan admin pembelajaran.</p>
</header>
<main>
{{range .}}
<section class="op" data-method="{{.Method}}" data-path="{{.Path}}">
  <div class="op-head">
    <span class="method">{{.Method}}</span>
    <code class="path">{{.Path}}</code>
    <span class="badge">{{accessLabel .Access}}</span>
  </div>
  <p class="summary">{{.Summary}}</p>
  {{range .Params}}
  <label class="param">{{.Name}} <span class="in">({{.In}}{{if .Required}}, wajib{{end}})</span>
    <input data-param="{{.Name}}" data-in="{{.In}}" value="{{.Example}}" autocomplete="off">
  </label>
  {{end}}
  <button type="button" class="try">Coba</button>
  <pre class="result" hidden></pre>
</section>
{{end}}
</main>
<script src="/api/docs/assets/docs.js"></script>
</body>
</html>
`))

func (h *Handler) docsPage(w http.ResponseWriter, r *http.Request) {
	var buf strings.Builder
	if err := docsTemplate.Execute(&buf, Routes()); err != nil {
		h.internalError(w, r, "render docs", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(buf.String()))
}
