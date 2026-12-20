package storage

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalStore_SaveOpenDelete(t *testing.T) {
	store, err := NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	key, size, err := store.Save(BucketMaterials, ".pdf", strings.NewReader("%PDF-1.4 sample"))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if !strings.HasPrefix(key, BucketMaterials+"/") || !strings.HasSuffix(key, ".pdf") {
		t.Fatalf("unexpected storage key %q", key)
	}
	if size != int64(len("%PDF-1.4 sample")) {
		t.Fatalf("unexpected size %d", size)
	}

	f, err := store.Open(key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(data) != "%PDF-1.4 sample" {
		t.Fatalf("unexpected content %q", string(data))
	}

	if err := store.Delete(key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Open(key); err == nil {
		t.Fatal("expected error opening deleted file")
	}
}

func TestLocalStore_RejectsTraversalAndUnknownBucket(t *testing.T) {
	store, err := NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	if _, _, err := store.Save("unknown", ".txt", strings.NewReader("x")); err == nil {
		t.Fatal("expected error for unknown bucket")
	}

	badKeys := []string{
		"",
		"../etc/passwd",
		"materials/../../secret",
		"/etc/passwd",
		"unknown/file.pdf",
		"materials/sub/nested.pdf",
	}
	for _, k := range badKeys {
		if _, err := store.Open(k); err == nil {
			t.Fatalf("expected error opening traversal/invalid key %q", k)
		}
		if err := store.Delete(k); err == nil {
			t.Fatalf("expected error deleting traversal/invalid key %q", k)
		}
	}
}

func TestLocalStore_RejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	store, err := NewLocalStore(root)
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Planted symlink inside a bucket pointing outside the root.
	if err := os.Symlink(outside, filepath.Join(root, BucketMaterials, "evil.pdf")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(BucketMaterials + "/evil.pdf"); err == nil {
		t.Fatal("expected symlinked storage file to be refused on Open")
	}
	if err := store.Delete(BucketMaterials + "/evil.pdf"); err == nil {
		t.Fatal("expected symlinked storage file to be refused on Delete")
	}
	if b, _ := os.ReadFile(outside); string(b) != "secret" {
		t.Fatal("outside file was touched through symlink")
	}
	// Symlinked bucket directory is refused at construction.
	root2 := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(root2, BucketMaterials)); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLocalStore(root2); err == nil {
		t.Fatal("expected symlinked bucket to be refused")
	}
}
