//go:build windows

package storage

import (
	"fmt"
	"os"
)

// FsyncDir verifies the directory exists on Windows. NTFS does not support
// FlushFileBuffers on directory handles (Sync fails with Access is denied),
// while the preceding file Sync already flushed file bytes and metadata.
func FsyncDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	return nil
}
