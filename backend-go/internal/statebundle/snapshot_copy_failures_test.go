package statebundle

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSQLiteBackupCopyRefusesUnavailableDestinationAndPreservesSource(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.sqlite")
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("CREATE TABLE metadata (id INTEGER NOT NULL); INSERT INTO metadata VALUES (42)"); err != nil {
		t.Fatal(err)
	}
	missingParent := filepath.Join(root, "missing", "snapshot.sqlite")
	if err := copySQLite(source, missingParent); err == nil {
		t.Fatal("SQLite backup copied into an unavailable directory")
	}
	occupied := filepath.Join(root, "occupied.sqlite")
	writeStateTestFile(t, occupied, "existing")
	if err := copySQLite(source, occupied); err == nil {
		t.Fatal("SQLite backup overwrote the destination")
	}
	if data, err := os.ReadFile(occupied); err != nil || string(data) != "existing" {
		t.Fatalf("occupied destination = %q, %v", data, err)
	}
	var number int
	if err := db.QueryRow("SELECT id FROM metadata").Scan(&number); err != nil || number != 42 {
		t.Fatalf("source database after failed copies = %d, %v", number, err)
	}
}

func TestSnapshotFileOperationsReportMissingOrUnreadableFiles(t *testing.T) {
	directory := t.TempDir()
	missing := filepath.Join(directory, "absent")
	output := filepath.Join(directory, "snapshot")
	if err := copyFile(missing, output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("copy missing source = %v", err)
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source created output: %v", err)
	}
	if _, err := describe(missing, "absent", false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("describe missing file = %v", err)
	}
	if err := syncFile(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sync missing file = %v", err)
	}
	if _, err := isSQLite(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inspect missing database = %v", err)
	}
	if _, err := describe(directory, "directory", false); err == nil {
		t.Fatal("described a directory as a snapshot file")
	}
	if err := copyFile(directory, output); err == nil {
		t.Fatal("copied a directory as a raw snapshot file")
	}
}
