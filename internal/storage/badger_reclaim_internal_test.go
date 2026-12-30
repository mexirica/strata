package storage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/dgraph-io/badger/v4"
)

func TestBadgerReclaimSpaceReopenFailureLeavesStorageClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failAt int
	}{
		{name: "level 0 compaction reopen", failAt: 1},
		{name: "final reopen", failAt: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := filepath.Join(t.TempDir(), "data")
			db, err := NewBadger(dir)
			if err != nil {
				t.Fatalf("NewBadger: %v", err)
			}
			if err := db.Put(ctx, []byte("chunk:kept"), []byte("kept")); err != nil {
				t.Fatalf("Put: %v", err)
			}
			injected := errors.New("injected open failure")
			opens := 0
			openBadger = func(opts badger.Options) (*badger.DB, error) {
				opens++
				if opens == tc.failAt {
					return nil, injected
				}
				return badger.Open(opts)
			}
			t.Cleanup(func() { openBadger = badger.Open })

			if _, err := db.ReclaimSpace(ctx); !errors.Is(err, injected) {
				t.Fatalf("ReclaimSpace: got %v, want injected failure", err)
			}
			if _, err := db.Get(ctx, []byte("chunk:kept")); !errors.Is(err, ErrClosed) {
				t.Fatalf("Get after failed reopen: got %v, want ErrClosed", err)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("Close after failed reopen: %v", err)
			}

			openBadger = badger.Open
			reopened, err := NewBadger(dir)
			if err != nil {
				t.Fatalf("directory lock or data not released: %v", err)
			}
			defer reopened.Close()
			if got, err := reopened.Get(ctx, []byte("chunk:kept")); err != nil || string(got) != "kept" {
				t.Fatalf("Get after reopen: %q, %v", got, err)
			}
		})
	}
}
