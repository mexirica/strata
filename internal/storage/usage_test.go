package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func TestUsage_AllocatedFilesAndPagination(t *testing.T) {
	dir := t.TempDir()
	var want int64
	for index := range 201 {
		path := filepath.Join(dir, strconv.Itoa(index))
		if err := os.WriteFile(path, []byte("allocated"), 0o600); err != nil {
			t.Fatal(err)
		}
		var stat unix.Stat_t
		if err := unix.Stat(path, &stat); err != nil {
			t.Fatal(err)
		}
		want += stat.Blocks * 512
	}
	sparsePath := filepath.Join(dir, "sparse")
	sparse, err := os.Create(sparsePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := sparse.Truncate(1 << 30); err != nil {
		t.Fatal(err)
	}
	if err := sparse.Close(); err != nil {
		t.Fatal(err)
	}
	var stat unix.Stat_t
	if err := unix.Stat(sparsePath, &stat); err != nil {
		t.Fatal(err)
	}
	want += stat.Blocks * 512
	if err := os.Symlink(sparsePath, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "subdirectory"), 0o700); err != nil {
		t.Fatal(err)
	}
	b := &Badger{directory: dir}
	physical, available, err := b.Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if physical != want || available <= 0 {
		t.Fatalf("physical=%d want=%d available=%d", physical, want, available)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := b.Usage(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled usage: %v", err)
	}
	b.directory = filepath.Join(dir, "missing")
	if _, _, err := b.Usage(context.Background()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing usage directory: %v", err)
	}
}

func TestReadOnlyBadger_DoesNotInitializeEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	db, err := NewReadOnlyBadger(dir)
	if err == nil {
		_ = db.Close()
		t.Fatal("read-only open initialized an empty directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("read-only open created files: %v", entries)
	}
}

func TestAllocatedRegularFileBytes_SkipsDisappearedEntry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "compacted-table")
	if err := os.WriteFile(path, []byte("table"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("ReadDir returned %d entries, want 1", len(entries))
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()

	allocated, regular, err := allocatedRegularFileBytes(int(directory.Fd()), entries[0].Name())
	if err != nil {
		t.Fatalf("disappeared entry returned error: %v", err)
	}
	if regular || allocated != 0 {
		t.Fatalf("disappeared entry result = (%d, %t), want (0, false)", allocated, regular)
	}

	if _, _, err := allocatedRegularFileBytes(-1, entries[0].Name()); err == nil {
		t.Fatal("non-ENOENT stat error was ignored")
	}
}
