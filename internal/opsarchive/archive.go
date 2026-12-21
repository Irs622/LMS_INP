// Package opsarchive implements the encrypted backup archive format used by
// deploy/scripts/backup.sh and restore.sh, plus safe tar extraction.
//
// Format v2 (current): authenticated encryption, streaming.
//
//	magic "INPBAK2\n" | salt(16) | noncePrefix(8) | frames...
//	frame = uint32be(len) | AES-256-GCM ciphertext (len bytes, tag included)
//	key   = PBKDF2-HMAC-SHA256(passphrase, salt, 600000, 32)
//	nonce = noncePrefix || uint32be(frameIndex)
//	AAD   = header || uint32be(frameIndex) || finalFlag(0/1)
//
// The final frame is an empty plaintext frame with finalFlag=1, so a
// truncated archive (missing tail) fails authentication instead of silently
// decrypting a prefix. Any bit flip, reordering, or truncation is detected.
//
// Format v1 (legacy, decrypt-only): openssl enc -aes-256-cbc -pbkdf2
// -iter 200000 -salt ("Salted__" header). Old archives stay restorable, but
// CBC has no authentication, so callers must warn loudly; new backups are
// always written as v2.
package opsarchive

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// MinPassphraseLen is the minimum length for NEW archives. PBKDF2 slows
// guessing but cannot save a short passphrase; legacy archives with shorter
// passphrases stay decryptable (restore must never be blocked by this).
const MinPassphraseLen = 16

// Extraction quotas: a backup archive is trusted only after AEAD +
// checksums, but a corrupt/hostile archive must not fill the disk before
// verification completes. Caps are generous for this LMS (52 MiB uploads)
// and overridable for storage via OPS_MAX_STORAGE_BYTES in cmd/ops.
const (
	MaxArchiveEntryBytes = 8 << 30  // per file inside the outer tar
	MaxArchiveTotalBytes = 16 << 30 // whole outer tar payload
	MaxStorageFiles      = 200000
	MaxStorageFileBytes  = 2 << 30
	MaxStorageTotalBytes = 20 << 30
	maxMetadataBytes     = 1 << 20
)

const (
	magicV2        = "INPBAK2\n"
	saltLen        = 16
	noncePrefixLen = 8
	headerLen      = len(magicV2) + saltLen + noncePrefixLen
	framePlainLen  = 1 << 20 // 1 MiB plaintext per AEAD frame
	pbkdf2Iter     = 600000
	legacyIter     = 200000
)

// IsV2 reports whether the archive starts with the v2 AEAD magic.
func IsV2(head []byte) bool { return bytes.HasPrefix(head, []byte(magicV2)) }

func deriveKey(passphrase, salt []byte, iter int) []byte {
	key, err := pbkdf2.Key(sha256.New, string(passphrase), salt, iter, 32)
	if err != nil {
		panic(err) // iter/keyLength are constants; cannot fail
	}
	return key
}

// Encrypt streams plaintext from r to w as a v2 AEAD archive.
func Encrypt(w io.Writer, r io.Reader, passphrase []byte) error {
	if len(passphrase) < MinPassphraseLen {
		return fmt.Errorf("passphrase too short for a new archive: %d chars, minimum %d (generate one with: openssl rand -base64 48)", len(passphrase), MinPassphraseLen)
	}
	salt := make([]byte, saltLen)
	noncePrefix := make([]byte, noncePrefixLen)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	if _, err := rand.Read(noncePrefix); err != nil {
		return err
	}
	header := make([]byte, 0, headerLen)
	header = append(header, magicV2...)
	header = append(header, salt...)
	header = append(header, noncePrefix...)
	if _, err := w.Write(header); err != nil {
		return err
	}
	block, err := aes.NewCipher(deriveKey(passphrase, salt, pbkdf2Iter))
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	br := bufio.NewReaderSize(r, framePlainLen)
	buf := make([]byte, framePlainLen)
	var idx uint32
	for {
		n, readErr := io.ReadFull(br, buf)
		final := errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF)
		if readErr != nil && !final {
			return readErr
		}
		if err := writeFrame(w, gcm, header, noncePrefix, idx, buf[:n], false); err != nil {
			return err
		}
		idx++
		if final {
			break
		}
	}
	// Authenticated terminator: proves the archive was not truncated.
	return writeFrame(w, gcm, header, noncePrefix, idx, nil, true)
}

func frameAAD(header []byte, idx uint32, final bool) []byte {
	aad := make([]byte, 0, len(header)+5)
	aad = append(aad, header...)
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], idx)
	aad = append(aad, b[:]...)
	if final {
		aad = append(aad, 1)
	} else {
		aad = append(aad, 0)
	}
	return aad
}

func writeFrame(w io.Writer, gcm cipher.AEAD, header, noncePrefix []byte, idx uint32, plain []byte, final bool) error {
	nonce := make([]byte, 0, 12)
	nonce = append(nonce, noncePrefix...)
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], idx)
	nonce = append(nonce, b[:]...)
	ct := gcm.Seal(nil, nonce, plain, frameAAD(header, idx, final))
	var lb [4]byte
	binary.BigEndian.PutUint32(lb[:], uint32(len(ct)))
	if _, err := w.Write(lb[:]); err != nil {
		return err
	}
	_, err := w.Write(ct)
	return err
}

// Decrypt streams an archive (v2 AEAD, or legacy v1 CBC) to w. It returns
// legacy=true for v1 archives so callers can warn that CBC is unauthenticated
// and integrity rests on the checksums alone.
func Decrypt(w io.Writer, r io.Reader, passphrase []byte) (legacy bool, err error) {
	if len(passphrase) == 0 {
		return false, errors.New("empty passphrase")
	}
	br := bufio.NewReaderSize(r, 64<<10)
	head, err := br.Peek(len(magicV2))
	if err != nil && len(head) == 0 {
		return false, fmt.Errorf("read archive header: %w", err)
	}
	if IsV2(head) {
		return false, decryptV2(w, br, passphrase)
	}
	return true, decryptLegacyCBC(w, br, passphrase)
}

func decryptV2(w io.Writer, br *bufio.Reader, passphrase []byte) error {
	header := make([]byte, headerLen)
	if _, err := io.ReadFull(br, header); err != nil {
		return fmt.Errorf("read v2 header: %w", err)
	}
	salt := header[len(magicV2) : len(magicV2)+saltLen]
	noncePrefix := header[len(magicV2)+saltLen:]
	block, err := aes.NewCipher(deriveKey(passphrase, salt, pbkdf2Iter))
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	var idx uint32
	for {
		var lb [4]byte
		if _, err := io.ReadFull(br, lb[:]); err != nil {
			return fmt.Errorf("archive truncated before authenticated terminator (frame %d): %w", idx, err)
		}
		ctLen := binary.BigEndian.Uint32(lb[:])
		if ctLen > framePlainLen+64 {
			return fmt.Errorf("frame %d length %d exceeds maximum", idx, ctLen)
		}
		ct := make([]byte, ctLen)
		if _, err := io.ReadFull(br, ct); err != nil {
			return fmt.Errorf("archive truncated in frame %d: %w", idx, err)
		}
		nonce := make([]byte, 0, 12)
		nonce = append(nonce, noncePrefix...)
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], idx)
		nonce = append(nonce, b[:]...)
		// Try non-final first, then the terminator form.
		plain, openErr := gcm.Open(nil, nonce, ct, frameAAD(header, idx, false))
		if openErr != nil {
			plain, openErr = gcm.Open(nil, nonce, ct, frameAAD(header, idx, true))
			if openErr != nil {
				return fmt.Errorf("archive authentication failed at frame %d (wrong passphrase or corrupted/tampered archive)", idx)
			}
			if len(plain) != 0 {
				return fmt.Errorf("terminator frame %d is not empty", idx)
			}
			// Nothing may follow the terminator.
			if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
				return errors.New("trailing data after archive terminator")
			}
			return nil
		}
		if _, err := w.Write(plain); err != nil {
			return err
		}
		idx++
	}
}

func decryptLegacyCBC(w io.Writer, br *bufio.Reader, passphrase []byte) error {
	head := make([]byte, 16)
	if _, err := io.ReadFull(br, head); err != nil {
		return fmt.Errorf("read legacy header: %w", err)
	}
	if string(head[:8]) != "Salted__" {
		return errors.New("unrecognized archive format (neither INPBAK2 AEAD nor legacy openssl Salted__)")
	}
	salt := head[8:16]
	// openssl enc -pbkdf2 derives key+IV (32+16 bytes) in one PBKDF2 run.
	derived, err := pbkdf2.Key(sha256.New, string(passphrase), salt, legacyIter, 48)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(derived[:32])
	if err != nil {
		return err
	}
	mode := cipher.NewCBCDecrypter(block, derived[32:48])
	buf := make([]byte, 64<<10)
	var carry []byte
	for {
		n, readErr := br.Read(buf)
		eof := errors.Is(readErr, io.EOF)
		if n > 0 || eof {
			data := append(carry, buf[:n]...)
			// Keep the last block back for PKCS#7 unpadding until EOF.
			usable := len(data)
			if !eof {
				usable = len(data) - aes.BlockSize
				if usable < 0 {
					usable = 0
				}
			}
			usable -= usable % aes.BlockSize
			if usable > 0 {
				plain := make([]byte, usable)
				mode.CryptBlocks(plain, data[:usable])
				if eof {
					plain, err = pkcs7Unpad(plain)
					if err != nil {
						return err
					}
				}
				if _, err := w.Write(plain); err != nil {
					return err
				}
			}
			carry = append([]byte(nil), data[usable:]...)
		}
		if eof {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if len(carry) != 0 {
		return errors.New("legacy archive length is not a multiple of the AES block size")
	}
	return nil
}

func pkcs7Unpad(b []byte) ([]byte, error) {
	if len(b) == 0 || len(b)%aes.BlockSize != 0 {
		return nil, errors.New("legacy archive has invalid padding (wrong passphrase?)")
	}
	pad := int(b[len(b)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(b) {
		return nil, errors.New("legacy archive has invalid padding (wrong passphrase?)")
	}
	for _, c := range b[len(b)-pad:] {
		if int(c) != pad {
			return nil, errors.New("legacy archive has invalid padding (wrong passphrase?)")
		}
	}
	return b[:len(b)-pad], nil
}

// --- Safe tar handling -------------------------------------------------------

// ArchiveEntries is the closed allowlist of files a backup archive may hold.
var ArchiveEntries = map[string]bool{
	"db.dump": true, "storage.tar.gz": true, "metadata.txt": true, "SHA256SUMS": true,
}

func cleanEntryName(name string) (string, error) {
	if name == "" || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("invalid tar entry name %q", name)
	}
	clean := path.Clean(name)
	if clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("tar entry %q escapes destination", name)
	}
	return clean, nil
}

// ExtractArchive decrypts nothing itself: it reads a plaintext backup tar
// from r and writes only allowlisted regular files into destDir (0600).
// Directories named "." are tolerated; symlinks, hardlinks, devices, and any
// other entry type or name are rejected before anything is written for that
// entry. It returns the entry names written.
func ExtractArchive(r io.Reader, destDir string) ([]string, error) {
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return nil, err
	}
	tr := tar.NewReader(r)
	var written []string
	var total int64
	seen := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return written, fmt.Errorf("read archive tar: %w", err)
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if name == "" || name == "." {
			if hdr.Typeflag == tar.TypeDir {
				continue
			}
			return written, fmt.Errorf("unexpected archive entry %q", hdr.Name)
		}
		clean, err := cleanEntryName(name)
		if err != nil {
			return written, err
		}
		if !ArchiveEntries[clean] {
			return written, fmt.Errorf("archive entry %q is not in the backup allowlist", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 { // 0 = legacy TypeRegA regular file
			return written, fmt.Errorf("archive entry %q is not a regular file (type %d)", hdr.Name, hdr.Typeflag)
		}
		if seen[clean] {
			return written, fmt.Errorf("duplicate archive entry %q", hdr.Name)
		}
		seen[clean] = true
		limit := int64(MaxArchiveEntryBytes)
		if clean == "metadata.txt" || clean == "SHA256SUMS" {
			limit = maxMetadataBytes
		}
		if hdr.Size < 0 || hdr.Size > limit {
			return written, fmt.Errorf("archive entry %q size %d exceeds quota %d", hdr.Name, hdr.Size, limit)
		}
		total += hdr.Size
		if total > MaxArchiveTotalBytes {
			return written, fmt.Errorf("archive payload exceeds total quota %d bytes", MaxArchiveTotalBytes)
		}
		out, err := os.OpenFile(filepath.Join(destDir, clean), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return written, err
		}
		// Explicit chmod: the caller's umask must not widen or narrow this.
		_ = out.Chmod(0o600)
		n, err := io.Copy(out, io.LimitReader(tr, limit+1))
		if err == nil && n > limit {
			err = fmt.Errorf("archive entry %q exceeds quota %d bytes", hdr.Name, limit)
		}
		if err != nil {
			out.Close()
			return written, fmt.Errorf("extract %s: %w", clean, err)
		}
		if err := out.Close(); err != nil {
			return written, err
		}
		written = append(written, clean)
	}
	return written, nil
}

// ExtractStorageTarGz safely extracts a storage.tar.gz into destDir.
// Only directories and regular files with relative, non-escaping names are
// accepted; symlinks/hardlinks/devices/FIFOs are rejected outright (storage
// holds only regular uploaded files), and no entry may traverse a symlinked
// parent inside destDir.
func ExtractStorageTarGz(r io.Reader, destDir string) (int, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return 0, fmt.Errorf("storage tar gzip: %w", err)
	}
	defer gz.Close()
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return 0, err
	}
	root, err := filepath.EvalSymlinks(destDir)
	if err != nil {
		return 0, err
	}
	tr := tar.NewReader(gz)
	files := 0
	var totalBytes int64
	maxTotal := int64(MaxStorageTotalBytes)
	if raw := os.Getenv("OPS_MAX_STORAGE_BYTES"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			maxTotal = v
		}
	}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return files, fmt.Errorf("read storage tar: %w", err)
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if name == "" || name == "." {
			continue
		}
		clean, err := cleanEntryName(name)
		if err != nil {
			return files, err
		}
		target := filepath.Join(root, filepath.FromSlash(clean))
		rel, err := filepath.Rel(root, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return files, fmt.Errorf("storage entry %q escapes destination", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := ensureNoSymlinkParents(root, target); err != nil {
				return files, err
			}
			if err := os.MkdirAll(target, 0o750); err != nil {
				return files, err
			}
			// Explicit chmod defeats a restrictive caller umask (restore
			// runs umask 077; dirs must stay group-readable for the app).
			_ = os.Chmod(target, 0o750)
		case tar.TypeReg, 0: // 0 = legacy TypeRegA regular file
			if err := ensureNoSymlinkParents(root, filepath.Dir(target)); err != nil {
				return files, err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
				return files, err
			}
			if fi, err := os.Lstat(target); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
				return files, fmt.Errorf("storage entry %q would overwrite a symlink", hdr.Name)
			}
			if files >= MaxStorageFiles {
				return files, fmt.Errorf("storage archive exceeds file-count quota %d", MaxStorageFiles)
			}
			if hdr.Size < 0 || hdr.Size > MaxStorageFileBytes {
				return files, fmt.Errorf("storage entry %q size %d exceeds per-file quota %d", hdr.Name, hdr.Size, MaxStorageFileBytes)
			}
			totalBytes += hdr.Size
			if totalBytes > maxTotal {
				return files, fmt.Errorf("storage archive exceeds total quota %d bytes (raise OPS_MAX_STORAGE_BYTES if this backup is legitimate)", maxTotal)
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
			if err != nil {
				return files, err
			}
			_ = out.Chmod(0o640)
			n, err := io.Copy(out, io.LimitReader(tr, MaxStorageFileBytes+1))
			if err == nil && n > MaxStorageFileBytes {
				err = fmt.Errorf("storage entry %q exceeds per-file quota", hdr.Name)
			}
			if err != nil {
				out.Close()
				return files, fmt.Errorf("extract storage %s: %w", clean, err)
			}
			if err := out.Close(); err != nil {
				return files, err
			}
			files++
		default:
			return files, fmt.Errorf("storage entry %q has forbidden type %d (links/devices are never restored)", hdr.Name, hdr.Typeflag)
		}
	}
	return files, nil
}

func ensureNoSymlinkParents(root, dir string) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return err
	}
	if rel == "." {
		return nil
	}
	cur := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil // deeper components cannot exist yet
		}
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("path component %s is a symlink; refusing to extract through it", cur)
		}
	}
	return nil
}

// VerifyArchiveDir checks an extracted archive directory: SHA256SUMS must
// exist, cover exactly the payload files present, and every hash must match;
// metadata.txt must exist and parse as key=value. Returns the metadata.
func VerifyArchiveDir(dir string) (map[string]string, error) {
	sumsRaw, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return nil, fmt.Errorf("archive missing SHA256SUMS manifest: %w", err)
	}
	expected := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(sumsRaw)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("malformed SHA256SUMS line %q", line)
		}
		name := strings.TrimPrefix(fields[1], "*")
		name = strings.TrimPrefix(name, "./")
		if !ArchiveEntries[name] || name == "SHA256SUMS" {
			return nil, fmt.Errorf("SHA256SUMS lists unexpected file %q", name)
		}
		if len(fields[0]) != 64 {
			return nil, fmt.Errorf("SHA256SUMS hash for %s is not SHA-256 hex", name)
		}
		expected[name] = strings.ToLower(fields[0])
	}
	for _, required := range []string{"db.dump", "metadata.txt"} {
		if _, ok := expected[required]; !ok {
			return nil, fmt.Errorf("SHA256SUMS does not cover %s", required)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Name() == "SHA256SUMS" {
			continue
		}
		want, ok := expected[e.Name()]
		if !ok {
			return nil, fmt.Errorf("archive file %s is not covered by SHA256SUMS", e.Name())
		}
		got, err := hashFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			return nil, fmt.Errorf("checksum mismatch for %s", e.Name())
		}
		delete(expected, e.Name())
	}
	if len(expected) > 0 {
		missing := make([]string, 0, len(expected))
		for k := range expected {
			missing = append(missing, k)
		}
		sort.Strings(missing)
		return nil, fmt.Errorf("SHA256SUMS lists files missing from archive: %s", strings.Join(missing, ", "))
	}
	metaRaw, err := os.ReadFile(filepath.Join(dir, "metadata.txt"))
	if err != nil {
		return nil, fmt.Errorf("archive missing metadata.txt: %w", err)
	}
	meta := map[string]string{}
	for _, line := range strings.Split(string(metaRaw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("malformed metadata line %q", line)
		}
		meta[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return meta, nil
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// DirManifest returns a deterministic manifest hash and file count for a
// directory tree: SHA-256 over sorted "relpath\0size\0sha256\n" lines.
// Symlinks are hashed by target path text and counted, never followed.
func DirManifest(root string) (string, int, error) {
	var lines []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			lines = append(lines, rel+"\x00symlink\x00"+target+"\n")
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("non-regular file in storage tree: %s", rel)
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		sum, err := hashFile(p)
		if err != nil {
			return err
		}
		lines = append(lines, rel+"\x00"+strconv.FormatInt(fi.Size(), 10)+"\x00"+sum+"\n")
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		io.WriteString(h, l)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), len(lines), nil
}

// ManifestStorageTarGz computes the storage manifest from the tar.gz stream
// itself — the exact bytes that will be restored — instead of re-walking
// the live storage directory after tar ran. Files created/deleted between
// tar and a directory walk used to make a successful backup fail restore
// with a manifest mismatch. Line format matches DirManifest; duplicate tar
// entries resolve last-wins, matching extraction. Symlink entries are
// rejected: storage must hold regular files only (backup preflight refuses
// symlinks so they never reach an archive; a hand-made archive with one is
// not restorable and must say so here, not halfway through restore).
func ManifestStorageTarGz(r io.Reader) (string, int, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return "", 0, fmt.Errorf("storage tar gzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	lines := map[string]string{}
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", 0, fmt.Errorf("read storage tar: %w", err)
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if name == "" || name == "." {
			continue
		}
		clean, err := cleanEntryName(name)
		if err != nil {
			return "", 0, err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg, 0:
			if hdr.Size < 0 || hdr.Size > MaxStorageFileBytes {
				return "", 0, fmt.Errorf("storage entry %q size %d exceeds per-file quota", hdr.Name, hdr.Size)
			}
			total += hdr.Size
			if total > MaxStorageTotalBytes {
				return "", 0, fmt.Errorf("storage archive exceeds total quota %d bytes", MaxStorageTotalBytes)
			}
			h := sha256.New()
			n, err := io.Copy(h, io.LimitReader(tr, MaxStorageFileBytes+1))
			if err != nil {
				return "", 0, fmt.Errorf("hash storage %s: %w", clean, err)
			}
			if n != hdr.Size {
				return "", 0, fmt.Errorf("storage entry %q truncated: header %d bytes, read %d", hdr.Name, hdr.Size, n)
			}
			lines[clean] = clean + "\x00" + strconv.FormatInt(n, 10) + "\x00" + fmt.Sprintf("%x", h.Sum(nil)) + "\n"
			if len(lines) > MaxStorageFiles {
				return "", 0, fmt.Errorf("storage archive exceeds file-count quota %d", MaxStorageFiles)
			}
		default:
			return "", 0, fmt.Errorf("storage entry %q has forbidden type %d (symlinks/links/devices are never backed up or restored)", hdr.Name, hdr.Typeflag)
		}
	}
	sorted := make([]string, 0, len(lines))
	for _, l := range lines {
		sorted = append(sorted, l)
	}
	sort.Strings(sorted)
	h := sha256.New()
	for _, l := range sorted {
		io.WriteString(h, l)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), len(sorted), nil
}

// VerifyArchiveStream verifies a plaintext backup tar from a stream without
// writing plaintext to disk: entry allowlist, quotas, inner SHA256SUMS
// coverage + hashes, metadata parse. Returns metadata. backup.sh uses it
// so verify-before-publish no longer leaves a second plaintext copy of the
// database on disk.
func VerifyArchiveStream(r io.Reader) (map[string]string, error) {
	tr := tar.NewReader(r)
	hashes := map[string]string{}
	var metaRaw, sumsRaw []byte
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read archive tar: %w", err)
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if name == "" || name == "." {
			if hdr.Typeflag == tar.TypeDir {
				continue
			}
			return nil, fmt.Errorf("unexpected archive entry %q", hdr.Name)
		}
		clean, err := cleanEntryName(name)
		if err != nil {
			return nil, err
		}
		if !ArchiveEntries[clean] {
			return nil, fmt.Errorf("archive entry %q is not in the backup allowlist", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 {
			return nil, fmt.Errorf("archive entry %q is not a regular file (type %d)", hdr.Name, hdr.Typeflag)
		}
		if _, dup := hashes[clean]; dup {
			return nil, fmt.Errorf("duplicate archive entry %q", hdr.Name)
		}
		limit := int64(MaxArchiveEntryBytes)
		if clean == "metadata.txt" || clean == "SHA256SUMS" {
			limit = maxMetadataBytes
		}
		if hdr.Size < 0 || hdr.Size > limit {
			return nil, fmt.Errorf("archive entry %q size %d exceeds quota %d", hdr.Name, hdr.Size, limit)
		}
		total += hdr.Size
		if total > MaxArchiveTotalBytes {
			return nil, fmt.Errorf("archive payload exceeds total quota %d bytes", MaxArchiveTotalBytes)
		}
		h := sha256.New()
		var sink io.Writer = h
		var buf *bytes.Buffer
		if clean == "metadata.txt" || clean == "SHA256SUMS" {
			buf = &bytes.Buffer{}
			sink = io.MultiWriter(h, buf)
		}
		n, err := io.Copy(sink, io.LimitReader(tr, limit+1))
		if err != nil {
			return nil, fmt.Errorf("read archive entry %s: %w", clean, err)
		}
		if n > limit {
			return nil, fmt.Errorf("archive entry %q exceeds quota %d bytes", hdr.Name, limit)
		}
		hashes[clean] = fmt.Sprintf("%x", h.Sum(nil))
		if buf != nil && clean == "metadata.txt" {
			metaRaw = buf.Bytes()
		}
		if buf != nil && clean == "SHA256SUMS" {
			sumsRaw = buf.Bytes()
		}
	}
	if sumsRaw == nil {
		return nil, errors.New("archive missing SHA256SUMS manifest")
	}
	if metaRaw == nil {
		return nil, errors.New("archive missing metadata.txt")
	}
	expected := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(sumsRaw)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("malformed SHA256SUMS line %q", line)
		}
		name := strings.TrimPrefix(strings.TrimPrefix(fields[1], "*"), "./")
		if !ArchiveEntries[name] || name == "SHA256SUMS" {
			return nil, fmt.Errorf("SHA256SUMS lists unexpected file %q", name)
		}
		if len(fields[0]) != 64 {
			return nil, fmt.Errorf("SHA256SUMS hash for %s is not SHA-256 hex", name)
		}
		expected[name] = strings.ToLower(fields[0])
	}
	for _, required := range []string{"db.dump", "metadata.txt"} {
		if _, ok := expected[required]; !ok {
			return nil, fmt.Errorf("SHA256SUMS does not cover %s", required)
		}
	}
	for name, got := range hashes {
		if name == "SHA256SUMS" {
			continue
		}
		want, ok := expected[name]
		if !ok {
			return nil, fmt.Errorf("archive file %s is not covered by SHA256SUMS", name)
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			return nil, fmt.Errorf("checksum mismatch for %s", name)
		}
		delete(expected, name)
	}
	if len(expected) > 0 {
		missing := make([]string, 0, len(expected))
		for k := range expected {
			missing = append(missing, k)
		}
		sort.Strings(missing)
		return nil, fmt.Errorf("SHA256SUMS lists files missing from archive: %s", strings.Join(missing, ", "))
	}
	meta := map[string]string{}
	for _, line := range strings.Split(string(metaRaw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("malformed metadata line %q", line)
		}
		meta[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return meta, nil
}
