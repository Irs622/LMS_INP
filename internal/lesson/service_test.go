package lesson

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func TestValidateAndDetectUpload(t *testing.T) {
	ext, mime, err := ValidateAndDetectUpload("panduan.pdf", []byte("%PDF-1.4\n1 0 obj\n"))
	if err != nil {
		t.Fatalf("expected valid pdf, got %v", err)
	}
	if ext != ".pdf" || mime != "application/pdf" {
		t.Fatalf("unexpected pdf result ext=%s mime=%s", ext, mime)
	}

	// Spoofed HTML disguised as .pdf must be rejected
	if _, _, err := ValidateAndDetectUpload("evil.pdf", []byte("<html><script>alert(1)</script></html>")); err == nil {
		t.Fatal("expected HTML disguised as PDF to be rejected")
	}

	// Disallowed executable/script extension must be rejected
	if _, _, err := ValidateAndDetectUpload("shell.sh", []byte("#!/bin/sh\necho hi\n")); err == nil {
		t.Fatal("expected .sh file to be rejected")
	}

	contentTypes := map[string]string{
		"word/document.xml":    `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`,
		"ppt/presentation.xml": `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/></Types>`,
		"xl/workbook.xml":      `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/></Types>`,
	}
	buildZip := func(entries ...string) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		mainPart := ""
		for _, name := range entries {
			if _, ok := contentTypes[name]; ok {
				mainPart = name
			}
		}
		for _, name := range entries {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatalf("create zip entry %s: %v", name, err)
			}
			body := "<xml/>"
			if name == "[Content_Types].xml" && mainPart != "" {
				body = contentTypes[mainPart]
			}
			_, _ = w.Write([]byte(body))
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip: %v", err)
		}
		return buf.Bytes()
	}

	// Plain .zip renamed to .docx must be rejected
	if _, _, err := ValidateAndDetectUpload("archive.docx", buildZip("readme.txt")); err == nil {
		t.Fatal("expected plain zip renamed to .docx to be rejected")
	}

	// Valid .xlsx renamed to .docx must be rejected
	xlsxBytes := buildZip("[Content_Types].xml", "xl/workbook.xml")
	if _, _, err := ValidateAndDetectUpload("sheet.docx", xlsxBytes); err == nil {
		t.Fatal("expected xlsx disguised as .docx to be rejected")
	}

	// Valid OOXML files must be accepted with exact MIME types
	ooxmlCases := []struct {
		filename string
		data     []byte
		wantExt  string
		wantMIME string
	}{
		{"modul.docx", buildZip("[Content_Types].xml", "word/document.xml"), ".docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"slide.pptx", buildZip("[Content_Types].xml", "ppt/presentation.xml"), ".pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
		{"nilai.xlsx", xlsxBytes, ".xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
	}
	// Planted entries without a real [Content_Types].xml declaration, and
	// macro payloads in a macro-free extension, must be rejected.
	planted := func() []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("[Content_Types].xml")
		_, _ = w.Write([]byte("<xml/>"))
		w, _ = zw.Create("word/document.xml")
		_, _ = w.Write([]byte("<xml/>"))
		_ = zw.Close()
		return buf.Bytes()
	}()
	if _, _, err := ValidateAndDetectUpload("planted.docx", planted); err == nil {
		t.Fatal("expected planted-entry docx without content-type declaration to be rejected")
	}
	if _, _, err := ValidateAndDetectUpload("macro.docx", buildZip("[Content_Types].xml", "word/document.xml", "word/vbaProject.bin")); err == nil {
		t.Fatal("expected macro payload docx to be rejected")
	}
	if _, _, err := ValidateAndDetectUpload("escape.docx", buildZip("[Content_Types].xml", "word/document.xml", "../evil.xml")); err == nil {
		t.Fatal("expected escaping zip entry to be rejected")
	}

	for _, tc := range ooxmlCases {
		gotExt, gotMIME, err := ValidateAndDetectUpload(tc.filename, tc.data)
		if err != nil {
			t.Fatalf("expected valid %s, got err: %v", tc.filename, err)
		}
		if gotExt != tc.wantExt || gotMIME != tc.wantMIME {
			t.Fatalf("unexpected result for %s: ext=%s mime=%s", tc.filename, gotExt, gotMIME)
		}
	}
}

func TestSafeVideoEmbedURLAndSafeURL(t *testing.T) {
	if got := SafeVideoEmbedURL("https://www.youtube.com/watch?v=dQw4w9WgXcQ"); got != "https://www.youtube-nocookie.com/embed/dQw4w9WgXcQ" {
		t.Fatalf("unexpected youtube embed: %q", got)
	}
	if got := SafeVideoEmbedURL("https://youtu.be/abc123"); got != "https://www.youtube-nocookie.com/embed/abc123" {
		t.Fatalf("unexpected youtu.be embed: %q", got)
	}
	if got := SafeVideoEmbedURL("https://vimeo.com/987654"); got != "https://player.vimeo.com/video/987654" {
		t.Fatalf("unexpected vimeo embed: %q", got)
	}
	for _, bad := range []string{
		"https://www.youtube.com/watch?v=abc123?autoplay=1",
		"https://youtu.be/abc%2f..%2fsecret",
		"https://www.youtube.com/embed/abc123/extra",
		"https://vimeo.com/123abc",
		"https://vimeo.com/../../etc",
	} {
		if got := SafeVideoEmbedURL(bad); got != "" {
			t.Errorf("SafeVideoEmbedURL(%q) = %q, want rejected", bad, got)
		}
	}
	if got := SafeVideoEmbedURL("javascript:alert(1)"); got != "" {
		t.Fatalf("expected javascript: URL to be rejected, got %q", got)
	}
	if err := ValidateSafeURL("javascript:alert(1)"); err == nil {
		t.Fatal("expected ValidateSafeURL to reject javascript:")
	}
}

func TestCheckUploadQuota(t *testing.T) {
	if err := checkUploadQuota(0, 0, 0, 10<<20); err != nil {
		t.Fatalf("expected normal upload to pass quota: %v", err)
	}
	if err := checkUploadQuota(MaxCourseMaterialFiles, 0, 0, 1024); err == nil {
		t.Fatal("expected course file count quota error")
	}
	if err := checkUploadQuota(1, MaxCourseMaterialBytes, 0, 1); err == nil {
		t.Fatal("expected course byte quota error")
	}
	if err := checkUploadQuota(1, 0, MaxUserMaterialBytes, 1); err == nil {
		t.Fatal("expected user byte quota error")
	}
}

func TestHasActivePDFContent(t *testing.T) {
	clean := []byte("%PDF-1.7\n1 0 obj << /Type /Catalog >> endobj\n")
	if hasActivePDFContent(strings.NewReader(string(clean)), int64(len(clean))) {
		t.Fatal("clean PDF flagged as active")
	}
	for _, bad := range []string{
		"%PDF-1.7\n<< /OpenAction << /S /JavaScript /JS (alert(1)) >> >>",
		"%PDF-1.7\n<< /S /Launch /F (cmd.exe) >>",
		"%PDF-1.7\n<< /Type /EmbeddedFile >>",
	} {
		if !hasActivePDFContent(strings.NewReader(bad), int64(len(bad))) {
			t.Errorf("expected active PDF payload to be rejected: %q", bad)
		}
	}
}

func TestSanitizeMaterialImageStripsTrailingPayload(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	marker := []byte("POLYGLOT_TAIL_PAYLOAD")
	withTail := append(buf.Bytes(), marker...)
	clean, err := sanitizeMaterialImage(".png", bytes.NewReader(withTail))
	if err != nil {
		t.Fatalf("sanitizeMaterialImage: %v", err)
	}
	if bytes.Contains(clean, marker) {
		t.Fatal("expected trailing payload to be stripped after re-encode")
	}
}
