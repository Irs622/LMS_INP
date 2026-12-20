package web

import (
	"strings"
	"testing"
)

func TestRenderSafeMarkdownHTML_Formatting(t *testing.T) {
	input := strings.Join([]string{
		"# Judul Utama",
		"## Sub Judul",
		"",
		"Paragraf dengan **tebal**, *miring*, dan `kode_inline`.",
		"Baris kedua paragraf dengan [Tautan Resmi](https://inpartner.co.id/docs?a=1&b=2).",
		"",
		"- Poin satu",
		"- Poin **dua**",
		"",
		"1. Langkah pertama",
		"2. Langkah kedua",
		"",
		"> Catatan penting untuk peserta.",
		"",
		"---",
		"",
		"```go",
		"fmt.Println(\"<hello>\")",
		"```",
	}, "\n")

	out := RenderSafeMarkdownHTML(input)
	wants := []string{
		`<div class="md-content">`,
		`<h1>Judul Utama</h1>`,
		`<h2>Sub Judul</h2>`,
		`<strong>tebal</strong>`,
		`<em>miring</em>`,
		`<code>kode_inline</code>`,
		`<br/>`,
		`<a href="https://inpartner.co.id/docs?a=1&amp;b=2" target="_blank" rel="noopener noreferrer">Tautan Resmi</a>`,
		`<ul><li>Poin satu</li><li>Poin <strong>dua</strong></li></ul>`,
		`<ol><li>Langkah pertama</li><li>Langkah kedua</li></ol>`,
		`<blockquote><p>Catatan penting untuk peserta.</p></blockquote>`,
		`<hr/>`,
		`<pre><code>fmt.Println(&#34;&lt;hello&gt;&#34;)</code></pre>`,
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Fatalf("expected output to contain %q\ngot:\n%s", want, out)
		}
	}
}

func TestRenderSafeMarkdownHTML_BlocksXSS(t *testing.T) {
	vectors := []string{
		`<script>alert(1)</script>`,
		`<img src=x onerror=alert(1)>`,
		`[klik](javascript:alert(1))`,
		`[klik](data:text/html,<script>alert(1)</script>)`,
		"**<svg onload=alert(1)>**",
	}

	for _, vec := range vectors {
		out := RenderSafeMarkdownHTML(vec)
		lower := strings.ToLower(out)
		for _, forbidden := range []string{"<script", "<img", "<svg", `href="javascript:`, `href="data:`} {
			if strings.Contains(lower, forbidden) {
				t.Fatalf("XSS vector %q produced unsafe output containing %q: %s", vec, forbidden, out)
			}
		}
	}

	if got := RenderSafeMarkdownHTML("   \n\t  "); got != "" {
		t.Fatalf("expected empty output for whitespace-only input, got %q", got)
	}
}

func TestRenderSafeMarkdownPathologicalInput(t *testing.T) {
	for _, src := range []string{strings.Repeat("[", 100000), strings.Repeat("[a", 50000)} {
		out := RenderSafeMarkdownHTML(src)
		if strings.Contains(out, "<a ") {
			t.Fatalf("pathological input rendered a link")
		}
	}
	deep := strings.Repeat("**", 200) + "x" + strings.Repeat("**", 200)
	if out := RenderSafeMarkdownHTML(deep); !strings.Contains(out, "x") {
		t.Fatalf("deep nesting lost content: %q", out)
	}
}
