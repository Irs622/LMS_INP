package opsarchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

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
	warnedTotal := false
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
		if !warnedTotal && total*100 >= int64(MaxArchiveTotalBytes)*QuotaWarnPercent {
			warnedTotal = true
			slog.Warn("archive extraction crossed quota warning threshold", "used_bytes", total, "quota_bytes", MaxArchiveTotalBytes, "threshold_pct", QuotaWarnPercent)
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
