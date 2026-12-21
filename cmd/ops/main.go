// Command ops is the backup-archive helper used by deploy/scripts/*.sh.
//
// It exists because `openssl enc` cannot do AEAD ciphers: new backup
// archives are AES-256-GCM (chunked, authenticated, truncation-evident)
// via internal/opsarchive, while legacy openssl AES-256-CBC archives stay
// decryptable. It also performs safe tar extraction (allowlist, no links,
// no path escape) that shell tar cannot guarantee.
//
// Usage:
//
//	ops version
//	ops encrypt          --passphrase-file F --in FILE --out FILE
//	ops decrypt          --passphrase-file F --in FILE --out FILE   (prints LEGACY_CBC=1 for v1)
//	ops extract-archive  --passphrase-file F --in FILE --dest DIR   (decrypt + safe extract + verify; prints metadata)
//	ops verify-archive   --passphrase-file F --in FILE              (decrypt to temp + verify; prints metadata)
//	ops extract-storage  --in storage.tar.gz --dest DIR
//	ops manifest         --dir DIR                                  (prints MANIFEST_SHA256=.. FILES=..)
//	ops manifest-tar     --in storage.tar.gz                        (manifest of the archived bytes)
//	ops sha256           --in FILE                                  (prints SHA256_HEX=.. SHA256_B64=..)
//	ops fsync-dir        --dir DIR                                  (durability barrier after rename)
//
// The passphrase is the first line of the passphrase file (same semantics
// as openssl -pass file:), never taken from argv or the environment.
package main

import (
	"crypto/sha256"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inpartner-lms/internal/buildinfo"
	"inpartner-lms/internal/opsarchive"
)

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "ERROR: "+format+"\n", args...)
	os.Exit(1)
}

func readPassphrase(path string) []byte {
	if path == "" {
		fail("--passphrase-file is required")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		fail("read passphrase file: %v", err)
	}
	line := string(raw)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimSuffix(line, "\r")
	if line == "" {
		fail("passphrase file %s is empty", path)
	}
	if len(line) < opsarchive.MinPassphraseLen {
		fmt.Fprintf(os.Stderr, "WARN: passphrase is only %d chars (minimum %d for new archives); rotate it: openssl rand -base64 48\n", len(line), opsarchive.MinPassphraseLen)
	}
	return []byte(line)
}

func openIn(path string) *os.File {
	if path == "" {
		fail("--in is required")
	}
	f, err := os.Open(path)
	if err != nil {
		fail("open --in: %v", err)
	}
	return f
}

// createOut creates the output atomically-ish: write to a temp file in the
// same directory, fsync, rename. A crash never leaves a partial file under
// the final name.
func createOut(path string) (*os.File, func() error, func()) {
	if path == "" {
		fail("--out is required")
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".ops-tmp-*")
	if err != nil {
		fail("create temp output: %v", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		fail("chmod temp output: %v", err)
	}
	commit := func() error {
		if err := tmp.Sync(); err != nil {
			return err
		}
		if err := tmp.Close(); err != nil {
			return err
		}
		if err := os.Rename(tmp.Name(), path); err != nil {
			return err
		}
		return fsyncDir(dir)
	}
	abort := func() {
		tmp.Close()
		os.Remove(tmp.Name())
	}
	return tmp, commit, abort
}

// fsyncDir makes a rename inside dir durable across a crash/power loss.
func fsyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func printMetadata(meta map[string]string) {
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("METADATA_%s=%s\n", strings.ToUpper(k), meta[k])
	}
}

// extractAndVerify decrypts the archive into dest (which must be empty or
// nonexistent), safely extracts it, verifies inner checksums + metadata,
// and returns the metadata.
func extractAndVerify(passphrase []byte, inPath, dest string) map[string]string {
	in := openIn(inPath)
	defer in.Close()
	pr, pw := io.Pipe()
	decErr := make(chan error, 1)
	legacy := false
	go func() {
		var err error
		legacy, err = opsarchive.Decrypt(pw, in, passphrase)
		pw.CloseWithError(err)
		decErr <- err
	}()
	_, extractErr := opsarchive.ExtractArchive(pr, dest)
	// Drain so the decrypt goroutine can finish even on extract failure.
	io.Copy(io.Discard, pr)
	if err := <-decErr; err != nil {
		fail("decrypt archive: %v", err)
	}
	if extractErr != nil {
		fail("extract archive: %v", extractErr)
	}
	if legacy {
		fmt.Println("LEGACY_CBC=1")
		fmt.Fprintln(os.Stderr, "WARN: legacy AES-256-CBC archive (unauthenticated); integrity rests on checksums only. New backups use AEAD.")
	} else {
		fmt.Println("LEGACY_CBC=0")
	}
	meta, err := opsarchive.VerifyArchiveDir(dest)
	if err != nil {
		fail("verify archive: %v", err)
	}
	return meta
}

func main() {
	if len(os.Args) < 2 {
		fail("usage: ops <version|encrypt|decrypt|extract-archive|verify-archive|extract-storage|manifest|manifest-tar|sha256|fsync-dir> [flags]")
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	passFile := fs.String("passphrase-file", "", "file whose first line is the passphrase")
	inPath := fs.String("in", "", "input file")
	outPath := fs.String("out", "", "output file")
	dest := fs.String("dest", "", "destination directory")
	dir := fs.String("dir", "", "directory to manifest")
	fs.Parse(os.Args[2:])

	switch cmd {
	case "version":
		fmt.Println(buildinfo.Version)
	case "encrypt":
		pass := readPassphrase(*passFile)
		in := openIn(*inPath)
		defer in.Close()
		out, commit, abort := createOut(*outPath)
		if err := opsarchive.Encrypt(out, in, pass); err != nil {
			abort()
			fail("encrypt: %v", err)
		}
		if err := commit(); err != nil {
			fail("commit output: %v", err)
		}
	case "decrypt":
		pass := readPassphrase(*passFile)
		in := openIn(*inPath)
		defer in.Close()
		out, commit, abort := createOut(*outPath)
		legacy, err := opsarchive.Decrypt(out, in, pass)
		if err != nil {
			abort()
			fail("decrypt: %v", err)
		}
		if err := commit(); err != nil {
			fail("commit output: %v", err)
		}
		if legacy {
			fmt.Println("LEGACY_CBC=1")
		} else {
			fmt.Println("LEGACY_CBC=0")
		}
	case "extract-archive":
		if *dest == "" {
			fail("--dest is required")
		}
		meta := extractAndVerify(readPassphrase(*passFile), *inPath, *dest)
		printMetadata(meta)
	case "verify-archive":
		// Streaming verify: decrypt -> tar -> hash in memory. No plaintext
		// copy of the database ever lands on disk for a mere verification.
		pass := readPassphrase(*passFile)
		in := openIn(*inPath)
		defer in.Close()
		pr, pw := io.Pipe()
		decErr := make(chan error, 1)
		legacy := false
		go func() {
			var err error
			legacy, err = opsarchive.Decrypt(pw, in, pass)
			pw.CloseWithError(err)
			decErr <- err
		}()
		meta, verifyErr := opsarchive.VerifyArchiveStream(pr)
		io.Copy(io.Discard, pr)
		if err := <-decErr; err != nil {
			fail("decrypt archive: %v", err)
		}
		if verifyErr != nil {
			fail("verify archive: %v", verifyErr)
		}
		if legacy {
			fmt.Println("LEGACY_CBC=1")
			fmt.Fprintln(os.Stderr, "WARN: legacy AES-256-CBC archive (unauthenticated); integrity rests on checksums only. New backups use AEAD.")
		} else {
			fmt.Println("LEGACY_CBC=0")
		}
		printMetadata(meta)
	case "extract-storage":
		if *dest == "" {
			fail("--dest is required")
		}
		in := openIn(*inPath)
		defer in.Close()
		n, err := opsarchive.ExtractStorageTarGz(in, *dest)
		if err != nil {
			fail("extract storage: %v", err)
		}
		fmt.Printf("STORAGE_FILES=%d\n", n)
	case "manifest":
		if *dir == "" {
			fail("--dir is required")
		}
		sum, n, err := opsarchive.DirManifest(*dir)
		if err != nil {
			fail("manifest: %v", err)
		}
		fmt.Printf("MANIFEST_SHA256=%s\nFILES=%d\n", sum, n)
	case "manifest-tar":
		in := openIn(*inPath)
		defer in.Close()
		sum, n, err := opsarchive.ManifestStorageTarGz(in)
		if err != nil {
			fail("manifest-tar: %v", err)
		}
		fmt.Printf("MANIFEST_SHA256=%s\nFILES=%d\n", sum, n)
	case "sha256":
		in := openIn(*inPath)
		defer in.Close()
		h := sha256.New()
		if _, err := io.Copy(h, in); err != nil {
			fail("sha256: %v", err)
		}
		sum := h.Sum(nil)
		fmt.Printf("SHA256_HEX=%x\nSHA256_B64=%s\n", sum, base64.StdEncoding.EncodeToString(sum))
	case "fsync-dir":
		if *dir == "" {
			fail("--dir is required")
		}
		if err := fsyncDir(*dir); err != nil {
			fail("fsync-dir: %v", err)
		}
	default:
		fail("unknown command %q", cmd)
	}
}
