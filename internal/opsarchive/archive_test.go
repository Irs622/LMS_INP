package opsarchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	for _, size := range []int{0, 1, 100, framePlainLen, framePlainLen + 5, 2*framePlainLen + 123} {
		plain := make([]byte, size)
		rand.Read(plain)
		var enc bytes.Buffer
		if err := Encrypt(&enc, bytes.NewReader(plain), []byte("correct horse battery")); err != nil {
			t.Fatalf("size %d encrypt: %v", size, err)
		}
		var dec bytes.Buffer
		legacy, err := Decrypt(&dec, bytes.NewReader(enc.Bytes()), []byte("correct horse battery"))
		if err != nil || legacy {
			t.Fatalf("size %d decrypt: legacy=%v err=%v", size, legacy, err)
		}
		if !bytes.Equal(dec.Bytes(), plain) {
			t.Fatalf("size %d round trip mismatch", size)
		}
	}
}

func TestDecryptRejectsTamperTruncateWrongPass(t *testing.T) {
	plain := bytes.Repeat([]byte("data"), 1000)
	var enc bytes.Buffer
	if err := Encrypt(&enc, bytes.NewReader(plain), []byte("pw-long-enough-123")); err != nil {
		t.Fatal(err)
	}
	good := enc.Bytes()

	tampered := append([]byte(nil), good...)
	tampered[len(tampered)-20] ^= 0xff
	if _, err := Decrypt(&bytes.Buffer{}, bytes.NewReader(tampered), []byte("pw-long-enough-123")); err == nil {
		t.Fatal("tampered archive decrypted")
	}
	if _, err := Decrypt(&bytes.Buffer{}, bytes.NewReader(good[:len(good)-10]), []byte("pw-long-enough-123")); err == nil {
		t.Fatal("truncated archive decrypted")
	}
	if _, err := Decrypt(&bytes.Buffer{}, bytes.NewReader(good), []byte("wrong")); err == nil {
		t.Fatal("wrong passphrase decrypted")
	}
	extra := append(append([]byte(nil), good...), 0x42)
	if _, err := Decrypt(&bytes.Buffer{}, bytes.NewReader(extra), []byte("pw-long-enough-123")); err == nil {
		t.Fatal("archive with trailing garbage decrypted")
	}
}

// legacyEncrypt builds an openssl-enc compatible archive for the test.
func legacyEncrypt(t *testing.T, plain, pass []byte) []byte {
	t.Helper()
	salt := []byte("12345678")
	derived, err := pbkdf2.Key(sha256.New, string(pass), salt, legacyIter, 48)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := aes.NewCipher(derived[:32])
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	padded := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, derived[32:48]).CryptBlocks(ct, padded)
	return append(append([]byte("Salted__"), salt...), ct...)
}

func TestDecryptLegacyCBC(t *testing.T) {
	plain := []byte("legacy backup payload, not block aligned!")
	enc := legacyEncrypt(t, plain, []byte("old-pass"))
	var dec bytes.Buffer
	legacy, err := Decrypt(&dec, bytes.NewReader(enc), []byte("old-pass"))
	if err != nil || !legacy {
		t.Fatalf("legacy decrypt: legacy=%v err=%v", legacy, err)
	}
	if !bytes.Equal(dec.Bytes(), plain) {
		t.Fatal("legacy round trip mismatch")
	}
	if _, err := Decrypt(&bytes.Buffer{}, bytes.NewReader(enc), []byte("nope")); err == nil {
		t.Fatal("legacy wrong passphrase decrypted")
	}
}

func makeTar(t *testing.T, entries map[string]string, extra func(*tar.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range entries {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	if extra != nil {
		extra(tw)
	}
	tw.Close()
	return buf.Bytes()
}

func TestExtractArchiveAllowlist(t *testing.T) {
	dest := t.TempDir()
	good := makeTar(t, map[string]string{"./db.dump": "x", "metadata.txt": "mode=full\n"}, nil)
	written, err := ExtractArchive(bytes.NewReader(good), dest)
	if err != nil || len(written) != 2 {
		t.Fatalf("extract good: %v %v", written, err)
	}

	for name, tarBytes := range map[string][]byte{
		"escape":  makeTar(t, map[string]string{"../evil": "x"}, nil),
		"abs":     makeTar(t, map[string]string{"/etc/passwd": "x"}, nil),
		"unknown": makeTar(t, map[string]string{"evil.sh": "x"}, nil),
		"nested":  makeTar(t, map[string]string{"sub/db.dump": "x"}, nil),
		"symlink": makeTar(t, nil, func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "db.dump", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
		}),
		"hardlink": makeTar(t, nil, func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "db.dump", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"})
		}),
	} {
		if _, err := ExtractArchive(bytes.NewReader(tarBytes), t.TempDir()); err == nil {
			t.Fatalf("%s entry was extracted", name)
		}
	}
}

func TestExtractStorageRejectsLinksAndEscape(t *testing.T) {
	mk := func(extra func(*tar.Writer)) []byte {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: "./materials/", Typeflag: tar.TypeDir, Mode: 0o750})
		tw.WriteHeader(&tar.Header{Name: "./materials/a.pdf", Typeflag: tar.TypeReg, Mode: 0o640, Size: 3})
		tw.Write([]byte("pdf"))
		if extra != nil {
			extra(tw)
		}
		tw.Close()
		gz.Close()
		return buf.Bytes()
	}
	dest := filepath.Join(t.TempDir(), "storage")
	n, err := ExtractStorageTarGz(bytes.NewReader(mk(nil)), dest)
	if err != nil || n != 1 {
		t.Fatalf("extract storage: n=%d err=%v", n, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "materials", "a.pdf")); string(b) != "pdf" {
		t.Fatal("storage content mismatch")
	}
	for name, extra := range map[string]func(*tar.Writer){
		"escape": func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "../evil", Typeflag: tar.TypeReg, Size: 1})
			tw.Write([]byte("x"))
		},
		"symlink": func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "materials/link", Typeflag: tar.TypeSymlink, Linkname: "/etc"})
		},
		"device": func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "materials/dev", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3})
		},
	} {
		if _, err := ExtractStorageTarGz(bytes.NewReader(mk(extra)), filepath.Join(t.TempDir(), "s")); err == nil {
			t.Fatalf("%s storage entry extracted", name)
		}
	}
}

func TestVerifyArchiveDirAndManifest(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"db.dump": "dump", "metadata.txt": "mode=full\nhas_storage=false\n"}
	var sums strings.Builder
	for name, body := range files {
		os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600)
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256([]byte(body)), name)
	}
	os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o600)
	meta, err := VerifyArchiveDir(dir)
	if err != nil || meta["mode"] != "full" {
		t.Fatalf("verify: %v %v", meta, err)
	}
	// Tamper after checksumming.
	os.WriteFile(filepath.Join(dir, "db.dump"), []byte("evil"), 0o600)
	if _, err := VerifyArchiveDir(dir); err == nil {
		t.Fatal("tampered db.dump verified")
	}
	// Uncovered extra file.
	os.WriteFile(filepath.Join(dir, "db.dump"), []byte("dump"), 0o600)
	os.WriteFile(filepath.Join(dir, "storage.tar.gz"), []byte("x"), 0o600)
	if _, err := VerifyArchiveDir(dir); err == nil {
		t.Fatal("uncovered storage.tar.gz verified")
	}

	storage := t.TempDir()
	os.MkdirAll(filepath.Join(storage, "materials"), 0o750)
	os.WriteFile(filepath.Join(storage, "materials", "a.pdf"), []byte("pdf"), 0o640)
	sum1, n1, err := DirManifest(storage)
	if err != nil || n1 != 1 {
		t.Fatalf("manifest: %v %d %v", sum1, n1, err)
	}
	os.WriteFile(filepath.Join(storage, "materials", "a.pdf"), []byte("PDF"), 0o640)
	sum2, _, _ := DirManifest(storage)
	if sum1 == sum2 {
		t.Fatal("manifest did not change with content")
	}
}

func TestManifestTarMatchesDirAndStreamVerify(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "materials"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "materials", "a.pdf"), []byte("%PDF-x"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cert.txt"), []byte("cert"), 0o640); err != nil {
		t.Fatal(err)
	}
	dirSum, dirN, err := DirManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	var tarBuf bytes.Buffer
	gz := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gz)
	for name, body := range map[string]string{"./materials/a.pdf": "%PDF-x", "./cert.txt": "cert"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o640, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	tarSum, tarN, err := ManifestStorageTarGz(bytes.NewReader(tarBuf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if tarSum != dirSum || tarN != dirN {
		t.Fatalf("manifest mismatch tar=%s/%d dir=%s/%d", tarSum, tarN, dirSum, dirN)
	}
	// Symlink entry in storage tar is refused at manifest time.
	var linkBuf bytes.Buffer
	gz2 := gzip.NewWriter(&linkBuf)
	tw2 := tar.NewWriter(gz2)
	_ = tw2.WriteHeader(&tar.Header{Name: "./evil", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
	tw2.Close()
	gz2.Close()
	if _, _, err := ManifestStorageTarGz(bytes.NewReader(linkBuf.Bytes())); err == nil {
		t.Fatal("symlink storage entry accepted")
	}
}

func TestVerifyArchiveStreamAndShortPassphrase(t *testing.T) {
	if err := Encrypt(&bytes.Buffer{}, strings.NewReader("x"), []byte("short")); err == nil {
		t.Fatal("short passphrase accepted for new archive")
	}
	meta := "mode=full\nhas_storage=true\n"
	dump := "fake-dump"
	sums := fmt.Sprintf("%x  db.dump\n%x  metadata.txt\n", sha256.Sum256([]byte(dump)), sha256.Sum256([]byte(meta)))
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range map[string]string{"db.dump": dump, "metadata.txt": meta, "SHA256SUMS": sums} {
		if err := tw.WriteHeader(&tar.Header{Name: "./" + name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	got, err := VerifyArchiveStream(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if got["mode"] != "full" {
		t.Fatalf("meta=%v", got)
	}
}
