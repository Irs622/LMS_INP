package storage

import (
	"io"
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
