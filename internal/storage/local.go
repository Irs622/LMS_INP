package storage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

const (
	BucketMaterials    = "materials"
	BucketCertificates = "certificates"
	BucketThumbnails   = "thumbnails"
	BucketAvatars      = "avatars"
)

var allowedBuckets = map[string]struct{}{
	BucketMaterials:    {},
	BucketCertificates: {},
	BucketThumbnails:   {},
	BucketAvatars:      {},
}

// LocalStore stores uploaded materials, thumbnails, and certificate PDFs outside the public web root.
type LocalStore struct {
	rootDir string
}

// NewLocalStore creates a LocalStore rooted at rootDir and ensures required subdirectories exist.
func NewLocalStore(rootDir string) (*LocalStore, error) {
	absRoot, err := filepath.Abs(strings.TrimSpace(rootDir))
	if err != nil {
		return nil, fmt.Errorf("resolve storage root: %w", err)
	}
	if err := os.MkdirAll(absRoot, 0o750); err != nil {
		return nil, fmt.Errorf("create storage root: %w", err)
	}
	// Resolve symlinks in the root itself once (e.g. /var -> /private/var,
	// or an operator-mounted storage symlink) so per-file EvalSymlinks
	// checks compare canonical paths.
	canonicalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, fmt.Errorf("canonicalize storage root: %w", err)
	}
	for bucket := range allowedBuckets {
		bucketDir := filepath.Join(canonicalRoot, bucket)
		if err := os.MkdirAll(bucketDir, 0o750); err != nil {
			return nil, fmt.Errorf("create storage bucket %s: %w", bucket, err)
		}
		// A bucket that is itself a symlink escaping the root is refused:
		// storage keys must never resolve outside the root.
		resolved, err := filepath.EvalSymlinks(bucketDir)
		if err != nil {
			return nil, fmt.Errorf("resolve storage bucket %s: %w", bucket, err)
		}
		if resolved != bucketDir {
			return nil, fmt.Errorf("storage bucket %s is a symlink to %s; refusing symlinked buckets", bucket, resolved)
		}
	}
	return &LocalStore{rootDir: canonicalRoot}, nil
}

// Save writes content from r under a generated unpredictable key within bucket and returns the relative storage key.
func (s *LocalStore) Save(bucket, ext string, r io.Reader) (string, int64, error) {
	if _, ok := allowedBuckets[bucket]; !ok {
		return "", 0, fmt.Errorf("unsupported storage bucket %q", bucket)
	}

	cleanExt := strings.ToLower(strings.TrimSpace(ext))
	if cleanExt != "" && !strings.HasPrefix(cleanExt, ".") {
		cleanExt = "." + cleanExt
	}
	if strings.ContainsAny(cleanExt, `/\`) || strings.Contains(cleanExt, "..") {
		return "", 0, errors.New("invalid file extension")
	}

	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return "", 0, fmt.Errorf("generate storage key: %w", err)
	}

	relKey := filepath.ToSlash(filepath.Join(bucket, hex.EncodeToString(idBytes)+cleanExt))
	fullPath, err := s.resolvePath(relKey)
	if err != nil {
		return "", 0, err
	}

	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o640)
	if err != nil {
		return "", 0, fmt.Errorf("create storage file: %w", err)
	}

	n, copyErr := io.Copy(f, r)
	var syncErr error
	if copyErr == nil {
		syncErr = f.Sync()
	}
	closeErr := f.Close()
	if copyErr != nil {
		if rmErr := os.Remove(fullPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			slog.Warn("cleanup partial upload failed; file orphaned", "error", rmErr)
		}
		return "", 0, fmt.Errorf("write storage file: %w", copyErr)
	}
	if syncErr != nil {
		if rmErr := os.Remove(fullPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			slog.Warn("cleanup partial upload failed; file orphaned", "error", rmErr)
		}
		return "", 0, fmt.Errorf("fsync storage file: %w", syncErr)
	}
	if closeErr != nil {
		if rmErr := os.Remove(fullPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			slog.Warn("cleanup partial upload failed; file orphaned", "error", rmErr)
		}
		return "", 0, fmt.Errorf("close storage file: %w", closeErr)
	}
	if err := fsyncDir(filepath.Dir(fullPath)); err != nil {
		return "", 0, fmt.Errorf("fsync storage directory: %w", err)
	}

	return relKey, n, nil
}

// Open opens a stored file safely after validating against path traversal.
func (s *LocalStore) Open(storageKey string) (*os.File, error) {
	fullPath, err := s.resolvePath(storageKey)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, fmt.Errorf("open storage file: %w", err)
	}
	return f, nil
}

// WriteKey atomically writes data under an exact derived key (used for
// thumbnail variants, whose names derive from the original key). The
// write goes to a temp file in the same bucket and is renamed over the
// target, so a concurrent reader never sees a partial file and two
// concurrent generators cannot corrupt each other.
func (s *LocalStore) WriteKey(storageKey string, data []byte) error {
	fullPath, err := s.resolvePath(storageKey)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(fullPath), ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp storage file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o640); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp storage file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp storage file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fsync temp storage file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp storage file: %w", err)
	}
	if err := os.Rename(tmpName, fullPath); err != nil {
		return fmt.Errorf("rename storage file: %w", err)
	}
	if err := fsyncDir(filepath.Dir(fullPath)); err != nil {
		return fmt.Errorf("fsync storage directory: %w", err)
	}
	return nil
}

func fsyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// Exists reports whether a stored file is present.
func (s *LocalStore) Exists(storageKey string) bool {
	fullPath, err := s.resolvePath(storageKey)
	if err != nil {
		return false
	}
	fi, err := os.Stat(fullPath)
	return err == nil && fi.Mode().IsRegular()
}

// Delete removes a stored file if it exists.
func (s *LocalStore) Delete(storageKey string) error {
	fullPath, err := s.resolvePath(storageKey)
	if err != nil {
		return err
	}
	if err := os.Remove(fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete storage file: %w", err)
	}
	return nil
}

func (s *LocalStore) resolvePath(storageKey string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(strings.TrimSpace(storageKey)))
	if clean == "." || clean == "" || filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return "", errors.New("invalid storage key")
	}

	parts := strings.Split(clean, string(filepath.Separator))
	if len(parts) != 2 {
		return "", errors.New("invalid storage key format")
	}
	if _, ok := allowedBuckets[parts[0]]; !ok {
		return "", fmt.Errorf("unsupported storage bucket %q", parts[0])
	}

	fullPath := filepath.Join(s.rootDir, clean)
	rel, err := filepath.Rel(s.rootDir, fullPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("storage path escapes root directory")
	}
	// Symlink defense: the bucket directory must resolve to itself, and an
	// existing final component must be a regular file, never a symlink
	// (a planted symlink inside storage must not redirect reads/writes
	// outside the root). The file may not exist yet on Save.
	bucketDir := filepath.Join(s.rootDir, parts[0])
	resolvedBucket, err := filepath.EvalSymlinks(bucketDir)
	if err != nil {
		return "", fmt.Errorf("resolve storage bucket: %w", err)
	}
	if resolvedBucket != bucketDir {
		return "", errors.New("storage bucket resolves outside root directory")
	}
	if fi, err := os.Lstat(fullPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("storage key resolves through a symlink; refusing")
		}
		if resolved, err := filepath.EvalSymlinks(fullPath); err != nil || resolved != fullPath {
			return "", errors.New("storage path escapes root directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("stat storage path: %w", err)
	}
	return fullPath, nil
}

// CheckWritable proves the storage root and every bucket accept a new file
// as the current user. /healthz uses it so a restore that left storage
// owned by root (unwritable by the app user) reports degraded instead of ok.
func (s *LocalStore) CheckWritable() error {
	dirs := []string{s.rootDir}
	for bucket := range allowedBuckets {
		dirs = append(dirs, filepath.Join(s.rootDir, bucket))
	}
	for _, dir := range dirs {
		f, err := os.CreateTemp(dir, ".healthz-probe-*")
		if err != nil {
			return fmt.Errorf("storage dir %s not writable: %w", dir, err)
		}
		name := f.Name()
		if _, err := f.WriteString("ok"); err != nil {
			f.Close()
			os.Remove(name)
			return fmt.Errorf("storage dir %s write failed: %w", dir, err)
		}
		if err := f.Close(); err != nil {
			os.Remove(name)
			return fmt.Errorf("storage dir %s close failed: %w", dir, err)
		}
		if err := os.Remove(name); err != nil {
			return fmt.Errorf("storage dir %s probe cleanup failed: %w", dir, err)
		}
	}
	return nil
}
