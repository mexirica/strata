package storage

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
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
			t.Cleanup(func() { _ = db.Close() })
			if err := db.Put(ctx, []byte("chunk:kept"), []byte("kept")); err != nil {
				t.Fatalf("Put: %v", err)
			}
			injected := errors.New("injected open failure")
			opens := 0
			db.open = func(opts badger.Options) (*badger.DB, error) {
				opens++
				if opens == tc.failAt {
					return nil, injected
				}
				return badger.Open(opts)
			}

			if _, err := db.ReclaimSpace(ctx); !errors.Is(err, injected) {
				t.Fatalf("ReclaimSpace: got %v, want injected failure", err)
			}
			if _, err := db.Get(ctx, []byte("chunk:kept")); !errors.Is(err, ErrClosed) {
				t.Fatalf("Get after failed reopen: got %v, want ErrClosed", err)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("Close after failed reopen: %v", err)
			}

			reopened, err := NewBadger(dir)
			if err != nil {
				t.Fatalf("directory lock or data not released: %v", err)
			}
			t.Cleanup(func() { _ = reopened.Close() })
			if got, err := reopened.Get(ctx, []byte("chunk:kept")); err != nil || string(got) != "kept" {
				t.Fatalf("Get after reopen: %q, %v", got, err)
			}
		})
	}
}

// flattenLogger records whether Badger's Flatten ran, which has no other
// observable effect on a repository this small.
type flattenLogger struct{ flattened atomic.Bool }

func (l *flattenLogger) Infof(format string, _ ...any) {
	if strings.HasPrefix(format, "Level: ") {
		l.flattened.Store(true)
	}
}
func (*flattenLogger) Errorf(string, ...any)   {}
func (*flattenLogger) Warningf(string, ...any) {}
func (*flattenLogger) Debugf(string, ...any)   {}

func TestBadgerReclaimSpaceCancellationDuringReopenSkipsFlatten(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cancel      bool
		wantErr     error
		wantFlatten bool
	}{
		{name: "not canceled", wantFlatten: true},
		{name: "canceled during final reopen", cancel: true, wantErr: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			db, err := NewBadger(filepath.Join(t.TempDir(), "data"))
			if err != nil {
				t.Fatalf("NewBadger: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := db.Put(ctx, []byte("chunk:kept"), []byte("kept")); err != nil {
				t.Fatalf("Put: %v", err)
			}
			logger := &flattenLogger{}
			opens := 0
			db.open = func(opts badger.Options) (*badger.DB, error) {
				opens++
				if opens == 2 {
					opts.Logger = logger
					if tc.cancel {
						cancel()
					}
				}
				return badger.Open(opts)
			}

			if _, err := db.ReclaimSpace(ctx); !errors.Is(err, tc.wantErr) {
				t.Fatalf("ReclaimSpace: got %v, want %v", err, tc.wantErr)
			}
			if got := logger.flattened.Load(); got != tc.wantFlatten {
				t.Fatalf("flattened = %t, want %t", got, tc.wantFlatten)
			}
			if got, err := db.Get(context.Background(), []byte("chunk:kept")); err != nil || string(got) != "kept" {
				t.Fatalf("Get after ReclaimSpace: %q, %v", got, err)
			}
		})
	}
}
