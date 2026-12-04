package presetstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveCacheRejectsInvalidBundleAndOccupiedCachePaths(t *testing.T) {
	dir := t.TempDir()
	invalid := validBundle()
	invalid.SchemaVersion = CurrentSchemaVersion + 1
	for _, tc := range []struct {
		dir, want string
		bundle    *PresetBundle
	}{
		{" ", "cacheDir", validBundle()},
		{dir, "bundle", nil},
		{dir, "schemaVersion", invalid},
	} {
		if err := SaveCache(tc.dir, tc.bundle); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("SaveCache() = %v, want %q", err, tc.want)
		}
	}
	occupied := filepath.Join(dir, "operator-file")
	if err := os.WriteFile(occupied, []byte("local data"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := SaveCache(occupied, validBundle()); err == nil {
		t.Fatal("cache replaced an occupied directory path")
	}
	if got, err := os.ReadFile(occupied); err != nil || string(got) != "local data" {
		t.Fatalf("cache changed the existing file: %q, %v", got, err)
	}
	for _, name := range []string{bundleFileName, shaFileName} {
		t.Run(name, func(t *testing.T) {
			cache := t.TempDir()
			if err := os.Mkdir(filepath.Join(cache, name), 0755); err != nil {
				t.Fatal(err)
			}
			if err := SaveCache(cache, validBundle()); err == nil {
				t.Fatal("cache replaced an existing directory")
			}
			if entries, err := os.ReadDir(cache); err != nil || len(entries) != 1 || !entries[0].IsDir() || entries[0].Name() != name {
				t.Fatalf("failed save changed the cache directory: %+v, %v", entries, err)
			}
		})
	}
}

func TestCacheLoadRejectsInvalidDataEvenWithMatchingChecksum(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"malformed JSON", "{", "解析缓存 bundle"},
		{"invalid schema", `{"schemaVersion":999,"dataVersion":"2026.01.01-1"}`, "schemaVersion"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bytes := []byte(tc.body)
			if err := os.WriteFile(filepath.Join(dir, bundleFileName), bytes, 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, shaFileName), []byte(sha256Hex(bytes)+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
			if bundle, err := LoadCache(dir); bundle != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadCache() = %+v, %v, want %q", bundle, err, tc.want)
			}
		})
	}
}

func TestSaveCacheRemovesPartiallyPublishedFirstVersion(t *testing.T) {
	dir := t.TempDir()
	writer := atomicFileWriter
	t.Cleanup(func() { atomicFileWriter = writer })
	injected := errors.New("fixture checksum publication failure")
	atomicFileWriter = func(path string, data []byte, mode os.FileMode) error {
		if filepath.Base(path) == shaFileName {
			return injected
		}
		return writer(path, data, mode)
	}
	if err := SaveCache(dir, validBundle()); !errors.Is(err, injected) {
		t.Fatalf("SaveCache() = %v, want checksum error", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("partial first publish left cache artifacts: %+v, %v", entries, err)
	}
}
