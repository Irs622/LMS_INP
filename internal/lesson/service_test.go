package lesson

import "testing"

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
	if got := SafeVideoEmbedURL("javascript:alert(1)"); got != "" {
		t.Fatalf("expected javascript: URL to be rejected, got %q", got)
	}
	if err := ValidateSafeURL("javascript:alert(1)"); err == nil {
		t.Fatal("expected ValidateSafeURL to reject javascript:")
	}
}
