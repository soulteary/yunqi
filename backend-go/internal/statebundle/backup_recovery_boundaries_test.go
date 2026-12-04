package statebundle

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupFailureRemovesPartialBundleAndReleasesSourceLock(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		prepare    func(*testing.T, *Options, string)
	}{
		{"missing optional snapshot", "no such file", func(_ *testing.T, opts *Options, root string) { opts.SecretsPath = filepath.Join(root, "missing.env") }},
		{"directory in place of secrets", "source is not a regular file", func(_ *testing.T, opts *Options, root string) { opts.SecretsPath = root }},
		{"invalid SQLite body", "not a database", func(t *testing.T, opts *Options, _ string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(opts.StateDir, "broken.sqlite"), []byte("SQLite format 3\x00"+strings.Repeat("X", 200)), 0600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, root := fixture(t)
			tc.prepare(t, &opts, root)
			output := filepath.Join(root, "bundle")
			err := Backup(opts, output)
			if err == nil || (!strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.want)) && !errors.Is(err, os.ErrNotExist)) {
				t.Fatalf("Backup() = %v, want %q", err, tc.want)
			}
			if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed backup retained partial output: %v", err)
			}
			lock, err := Acquire(opts.ConfigPath, opts.StateDir)
			if err != nil {
				t.Fatalf("backup failure retained a source lock: %v", err)
			}
			if err := lock.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRestorePreservesOccupiedDestination(t *testing.T) {
	opts, root := fixture(t)
	bundle := filepath.Join(root, "bundle")
	if err := Backup(opts, bundle); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(root, "existing")
	if err := os.Mkdir(output, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(output, "retained")
	if err := os.WriteFile(path, []byte("local data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Restore(bundle, output); !errors.Is(err, os.ErrExist) {
		t.Fatalf("restore into existing directory = %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "local data" {
		t.Fatalf("restore changed the occupied destination: %q, %v", data, err)
	}
}
