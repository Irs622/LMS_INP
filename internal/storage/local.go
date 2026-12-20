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
)

var allowedBuckets = map[string]struct{}{
	BucketMaterials:    {},
	BucketCertificates: {},
	BucketThumbnails:   {},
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
	for bucket := range allowedBuckets {
		if err := os.MkdirAll(filepath.Join(absRoot, bucket), 0o750); err != nil {
			return nil, fmt.Errorf("create storage bucket %s: %w", bucket, err)
		}
	}
	return &LocalStore{rootDir: absRoot}, nil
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
	closeErr := f.Close()
	if copyErr != nil {
		if rmErr := os.Remove(fullPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			slog.Warn("cleanup partial upload failed; file orphaned", "error", rmErr)
		}
		return "", 0, fmt.Errorf("write storage file: %w", copyErr)
	}
	if closeErr != nil {
		if rmErr := os.Remove(fullPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			slog.Warn("cleanup partial upload failed; file orphaned", "error", rmErr)
		}
		return "", 0, fmt.Errorf("close storage file: %w", closeErr)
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
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", errors.New("storage path escapes root directory")
	}
	return fullPath, nil
}
