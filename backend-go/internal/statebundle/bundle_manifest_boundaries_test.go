package statebundle

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyRejectsMalformedManifestWithoutPublishingRestore(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		edit       func(Manifest) Manifest
	}{
		{"unsupported version", "unsupported or empty manifest", func(m Manifest) Manifest { m.Version++; return m }},
		{"empty file list", "unsupported or empty manifest", func(m Manifest) Manifest { m.Files = nil; return m }},
		{"unknown top-level entry", "invalid bundle entry", func(m Manifest) Manifest { m.Files[0].Path = "application.json"; return m }},
		{"negative length", "bundle size limit exceeded", func(m Manifest) Manifest { m.Files[0].Bytes = -1; return m }},
		{"oversized length", "bundle size limit exceeded", func(m Manifest) Manifest { m.Files[0].Bytes = maxBytes + 1; return m }},
		{"SQLite type mismatch", "SQLite manifest mismatch", func(m Manifest) Manifest { m.Files[0].SQLite = true; return m }},
		{"missing config entry", "missing config snapshot", func(m Manifest) Manifest { m.Files = m.Files[1:]; return m }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, root := fixture(t)
			bundle := filepath.Join(root, "bundle")
			if err := Backup(opts, bundle); err != nil {
				t.Fatal(err)
			}
			valid, err := Verify(bundle)
			if err != nil || len(valid.Files) == 0 || valid.Files[0].Path != "config/config.json" {
				t.Fatalf("fixture manifest = %+v, %v", valid, err)
			}
			writeBundleManifest(t, bundle, tc.edit(valid))
			output := filepath.Join(root, "restore")
			if err := Restore(bundle, output); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Restore() = %v, want %q", err, tc.want)
			}
			if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("restore created output for invalid manifest: %v", err)
			}
		})
	}
}

func TestVerifyChecksManifestAndDeclaredFileTypes(t *testing.T) {
	opts, root := fixture(t)
	bundle := filepath.Join(root, "bundle")
	if err := Backup(opts, bundle); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(bundle, "manifest.json")
	valid, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte(`{"version":1,"unknown":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(bundle); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("unexpected manifest field = %v", err)
	}
	if err := os.WriteFile(manifest, valid, 0600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(bundle, "config/config.json")
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(bundle); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing declared bundle file = %v", err)
	}
	if err := os.Mkdir(config, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(bundle); err == nil || !strings.Contains(err.Error(), "invalid bundle file") {
		t.Fatalf("directory in place of declared file = %v", err)
	}
}

func writeBundleManifest(t *testing.T, bundle string, manifest Manifest) {
	t.Helper()
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
