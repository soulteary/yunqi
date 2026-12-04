package statebundle

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcquireRejectsInvalidLockFileAndReleasesPreviouslyAcquiredLock(t *testing.T) {
	opts, _ := fixture(t)
	badLock := filepath.Join(opts.StateDir, ".yunqi-state.lock")
	if err := os.Mkdir(badLock, 0700); err != nil {
		t.Fatal(err)
	}
	if lock, err := Acquire(opts.ConfigPath, opts.StateDir); lock != nil || err == nil || !strings.Contains(err.Error(), "invalid state lock") {
		t.Fatalf("Acquire() invalid lock = %+v, %v", lock, err)
	}
	if err := os.Remove(badLock); err != nil {
		t.Fatal(err)
	}
	lock, err := Acquire(opts.ConfigPath, opts.StateDir)
	if err != nil {
		t.Fatalf("invalid second lock retained the config lock: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBundleOperationsRespectUnusableRootsAndParents(t *testing.T) {
	opts, root := fixture(t)
	output := filepath.Join(root, "bundle")
	bad := opts
	bad.StateDir = opts.SecretsPath
	if err := Backup(bad, output); err == nil || !strings.Contains(err.Error(), "state root must be a real directory") {
		t.Fatalf("backup with file as state directory = %v", err)
	}
	if lock, err := Acquire(opts.ConfigPath, opts.SecretsPath); lock != nil || err == nil {
		t.Fatalf("acquire file as state path = %+v, %v", lock, err)
	}
	if _, err := Verify(opts.SecretsPath); err == nil || !strings.Contains(err.Error(), "bundle root must be a real directory") {
		t.Fatalf("verify regular file = %v", err)
	}
	unavailable := filepath.Join(root, "absent", "bundle")
	if err := Backup(opts, unavailable); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup with missing destination parent = %v", err)
	}
	if err := Backup(opts, output); err != nil {
		t.Fatal(err)
	}
	if err := Restore(output, unavailable); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore with missing destination parent = %v", err)
	}
	if _, err := Verify(output); err != nil {
		t.Fatalf("failed restore changed source bundle: %v", err)
	}
}

func TestFileCopyAndSQLiteCopyPreserveOccupiedDestination(t *testing.T) {
	opts, root := fixture(t)
	t.Run("regular file", func(t *testing.T) {
		dest := filepath.Join(root, "occupied")
		if err := os.WriteFile(dest, []byte("retained"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := copyFile(opts.ConfigPath, dest); !errors.Is(err, os.ErrExist) {
			t.Fatalf("copy to occupied file = %v", err)
		}
		if data, err := os.ReadFile(dest); err != nil || string(data) != "retained" {
			t.Fatalf("copy changed occupied file: %q, %v", data, err)
		}
	})
	t.Run("invalid SQLite source", func(t *testing.T) {
		dest := filepath.Join(root, "candidate.sqlite")
		if err := copySQLite(opts.ConfigPath, dest); err == nil {
			t.Fatal("non-SQLite data was copied as a database")
		}
		if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid SQLite source created output: %v", err)
		}
	})
}
