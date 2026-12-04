package statebundle

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBackupCopiesOnlyAuthoritativeStateFiles(t *testing.T) {
	opts, root := fixture(t)
	// Shared configuration and state roots should not duplicate the config snapshot.
	opts.ConfigPath = filepath.Join(opts.StateDir, "config.json")
	writeStateTestFile(t, opts.ConfigPath, "{}")
	writeStateTestFile(t, filepath.Join(opts.StateDir, "logs"), "diagnostic log")
	if err := os.Mkdir(filepath.Join(opts.StateDir, "backups"), 0700); err != nil {
		t.Fatal(err)
	}
	writeStateTestFile(t, filepath.Join(opts.StateDir, "backups", "retained.json"), "{}")
	writeStateTestFile(t, filepath.Join(opts.StateDir, "orphan.db-wal"), "not a complete database")
	writeStateTestFile(t, filepath.Join(opts.StateDir, "orphan.db-shm"), "not a complete database")
	opts.ExternalSnapshot = "fixture-external"
	out := filepath.Join(root, "bundle")
	if err := Backup(opts, out); err != nil {
		t.Fatal(err)
	}
	manifest, err := Verify(out)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, file := range manifest.Files {
		paths = append(paths, file.Path)
	}
	if expected := []string{"config/config.json", "secrets.env", "state/conversation_state.json", "state/presets/price-review.json"}; !slices.Equal(paths, expected) {
		t.Fatalf("bundle files = %v, want %v", paths, expected)
	}
	if manifest.ExternalSnapshot != opts.ExternalSnapshot {
		t.Fatalf("external snapshot = %q, want %q", manifest.ExternalSnapshot, opts.ExternalSnapshot)
	}
}

func TestBackupAndVerifyReportUnavailableInputsWithoutOutput(t *testing.T) {
	opts, root := fixture(t)
	out := filepath.Join(root, "bundle")
	bad := opts
	bad.StateDir = filepath.Join(root, "missing")
	if err := Backup(bad, out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing state directory = %v", err)
	}
	if _, err := Verify(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing bundle = %v", err)
	}

	if err := os.Mkdir(out, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing manifest = %v", err)
	}
	marker := filepath.Join(out, ".bundle-incomplete")
	writeStateTestFile(t, marker, "")
	if _, err := Verify(out); err == nil || !strings.Contains(err.Error(), "incomplete bundle") {
		t.Fatalf("incomplete bundle = %v", err)
	}
	if err := Backup(opts, out); !errors.Is(err, os.ErrExist) {
		t.Fatalf("backup into existing bundle = %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("refused backup removed existing marker: %v", err)
	}
}

func writeStateTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}
