package storage_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/dgraph-io/badger/v4"
	"github.com/mexirica/strata/internal/storage"
)

const reclaimValueSize = 256 << 10

func reclaimValues(t *testing.T, count int) map[string][]byte {
	t.Helper()
	values := make(map[string][]byte, count)
	for i := range count {
		value := make([]byte, reclaimValueSize)
		if _, err := rand.Read(value); err != nil {
			t.Fatal(err)
		}
		values[fmt.Sprintf("chunk:%03d", i)] = value
	}
	return values
}

// deleteAllBut removes every value except keep and returns the removed byte count.
func deleteAllBut(t *testing.T, db *storage.Badger, values map[string][]byte, keep map[string]bool) int64 {
	t.Helper()
	var deleted int64
	for key, value := range values {
		if keep[key] {
			continue
		}
		if err := db.Delete(context.Background(), []byte(key)); err != nil {
			t.Fatalf("Delete %s: %v", key, err)
		}
		deleted += int64(len(value))
	}
	return deleted
}

func requireValues(t *testing.T, db *storage.Badger, values map[string][]byte, keep map[string]bool) {
	t.Helper()
	for key, want := range values {
		got, err := db.Get(context.Background(), []byte(key))
		if keep[key] {
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("Get retained %s: err=%v equal=%t", key, err, bytes.Equal(got, want))
			}
		} else if !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Get deleted %s: got %v, want ErrNotFound", key, err)
		}
	}
}

func TestBadger_ReclaimSpaceReturnsDeletedValueSpace(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	db, err := storage.NewBadger(dir)
	if err != nil {
		t.Fatalf("NewBadger: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	values := reclaimValues(t, 24)
	for key, value := range values {
		if err := db.Put(ctx, []byte(key), value); err != nil {
			t.Fatalf("Put %s: %v", key, err)
		}
	}
	keep := map[string]bool{"chunk:000": true, "chunk:001": true, "chunk:002": true, "chunk:003": true}
	deleted := deleteAllBut(t, db, values, keep)

	report, err := db.ReclaimSpace(ctx)
	if err != nil {
		t.Fatalf("ReclaimSpace: %v", err)
	}
	if report.ReclaimedBytes() < deleted/2 {
		t.Fatalf("reclaimed %d bytes after deleting %d: %+v", report.ReclaimedBytes(), deleted, report)
	}
	physical, _, err := db.Usage(ctx)
	if err != nil || physical != report.PhysicalBytesAfter {
		t.Fatalf("Usage after reclaim = %d (%v), report %+v", physical, err, report)
	}
	requireValues(t, db, values, keep)

	if err := db.Put(ctx, []byte("chunk:new"), []byte("written after reclaim")); err != nil {
		t.Fatalf("Put after reclaim: %v", err)
	}
	if _, err := db.ReclaimSpace(ctx); err != nil {
		t.Fatalf("repeated ReclaimSpace: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := storage.NewBadger(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	requireValues(t, reopened, values, keep)
	if got, err := reopened.Get(ctx, []byte("chunk:new")); err != nil || string(got) != "written after reclaim" {
		t.Fatalf("Get value written after reclaim: %q, %v", got, err)
	}
}

// Repositories written with Badger's previous defaults store chunk-sized values
// inline in LSM tables. They must stay readable and become reclaimable.
func TestBadger_ReclaimSpaceHandlesPreviousDefaultLayout(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	opts := badger.DefaultOptions(dir).WithSyncWrites(true)
	opts.Logger = nil
	legacy, err := badger.Open(opts)
	if err != nil {
		t.Fatalf("open with previous defaults: %v", err)
	}
	t.Cleanup(func() { _ = legacy.Close() })
	values := reclaimValues(t, 24)
	for key, value := range values {
		if err := legacy.Update(func(txn *badger.Txn) error { return txn.Set([]byte(key), value) }); err != nil {
			t.Fatalf("legacy Set %s: %v", key, err)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy: %v", err)
	}

	db, err := storage.NewBadger(dir)
	if err != nil {
		t.Fatalf("NewBadger on previous layout: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	all := make(map[string]bool, len(values))
	for key := range values {
		all[key] = true
	}
	requireValues(t, db, values, all)
	keep := map[string]bool{"chunk:000": true, "chunk:001": true, "chunk:002": true, "chunk:003": true}
	deleted := deleteAllBut(t, db, values, keep)

	report, err := db.ReclaimSpace(ctx)
	if err != nil {
		t.Fatalf("ReclaimSpace: %v", err)
	}
	if report.ReclaimedBytes() < deleted/2 {
		t.Fatalf("reclaimed %d bytes after deleting %d: %+v", report.ReclaimedBytes(), deleted, report)
	}
	requireValues(t, db, values, keep)
}

func TestBadger_ReclaimSpaceRejectsWithoutChangingStorage(t *testing.T) {
	key, value := []byte("chunk:kept"), []byte("kept")
	seeded := func(t *testing.T, db *storage.Badger) *storage.Badger {
		t.Helper()
		t.Cleanup(func() { _ = db.Close() })
		if err := db.Put(context.Background(), key, value); err != nil {
			t.Fatalf("seed: %v", err)
		}
		return db
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		open    func(t *testing.T) *storage.Badger
		wantErr error
	}{
		{
			name: "in-memory storage",
			ctx:  context.Background(),
			open: func(t *testing.T) *storage.Badger {
				db, err := storage.NewInMemoryBadger()
				if err != nil {
					t.Fatal(err)
				}
				return seeded(t, db)
			},
			wantErr: errors.ErrUnsupported,
		},
		{
			name: "read-only storage",
			ctx:  context.Background(),
			open: func(t *testing.T) *storage.Badger {
				dir := filepath.Join(t.TempDir(), "data")
				db, err := storage.NewBadger(dir)
				if err != nil {
					t.Fatal(err)
				}
				seeded(t, db)
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				readOnly, err := storage.NewReadOnlyBadger(dir)
				if err != nil {
					t.Fatal(err)
				}
				return readOnly
			},
			wantErr: errors.ErrUnsupported,
		},
		{
			name: "canceled context",
			ctx:  canceled,
			open: func(t *testing.T) *storage.Badger {
				db, err := storage.NewBadger(filepath.Join(t.TempDir(), "data"))
				if err != nil {
					t.Fatal(err)
				}
				return seeded(t, db)
			},
			wantErr: context.Canceled,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := tc.open(t)
			t.Cleanup(func() { _ = db.Close() })
			if _, err := db.ReclaimSpace(tc.ctx); !errors.Is(err, tc.wantErr) {
				t.Fatalf("ReclaimSpace: got %v, want %v", err, tc.wantErr)
			}
			if got, err := db.Get(context.Background(), key); err != nil || !bytes.Equal(got, value) {
				t.Fatalf("storage changed after rejected reclaim: %q, %v", got, err)
			}
		})
	}
}
