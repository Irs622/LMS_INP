package web

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"

	webassets "inpartner-lms/web"
)

var assetVersions = buildAssetVersions()

func buildAssetVersions() map[string]string {
	versions := make(map[string]string)
	_ = fs.WalkDir(webassets.StaticFS, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(webassets.StaticFS, path)
		if readErr != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		versions["/"+path] = hex.EncodeToString(sum[:5])
		return nil
	})
	return versions
}

// AssetURL appends a content-hashed query parameter for cache-busting embedded static files.
func AssetURL(assetPath string) string {
	if v, ok := assetVersions[assetPath]; ok && v != "" {
		return assetPath + "?v=" + v
	}
	return assetPath
}
