package storage

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dgraph-io/badger/v4"
)

// seedStorage writes enough keys for a table with several data blocks and
// returns the closed storage directory.
func seedStorage(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	db, err := NewBadger(dir)
	if err != nil {
		t.Fatalf("NewBadger: %v", err)
	}
	for i := range 500 {
		if err := db.Put(context.Background(), fmt.Appendf(nil, "manifest:%05d", i), make([]byte, 100)); err != nil {
			t.Fatalf("Put: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return dir
}

func TestBadgerOpenRejectsDamagedTables(t *testing.T) {
	// A table ends in [index][index length][checksum][checksum length].
	indexStart := func(data []byte) int {
		checksumLength := int(binary.BigEndian.Uint32(data[len(data)-4:]))
		lengthAt := len(data) - 8 - checksumLength
		return lengthAt - int(binary.BigEndian.Uint32(data[lengthAt:]))
	}
	flip := func(offset func([]byte) int) func(*testing.T, string) {
		return func(t *testing.T, path string) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			data[offset(data)] ^= 0xff
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		damage func(*testing.T, string)
	}{
		// Badger alone opens this table and silently lists none of its keys.
		{name: "first data block", damage: flip(func([]byte) int { return 20 })},
		{name: "index", damage: flip(func(data []byte) int { return indexStart(data) + 8 })},
		// Badger alone exits the process here.
		{name: "footer length", damage: flip(func(data []byte) int { return len(data) - 4 })},
		{name: "empty file", damage: func(t *testing.T, path string) {
			if err := os.Truncate(path, 0); err != nil {
				t.Fatalf("Truncate: %v", err)
			}
		}},
		{name: "missing file", damage: func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatalf("Remove: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := seedStorage(t)
			tables, err := filepath.Glob(filepath.Join(dir, "*.sst"))
			if err != nil || len(tables) != 1 {
				t.Fatalf("tables = %v, %v", tables, err)
			}
			tc.damage(t, tables[0])

			for _, open := range []func(string, ...Option) (*Badger, error){NewReadOnlyBadger, NewBadger} {
				db, err := open(dir)
				if !errors.Is(err, ErrCorrupted) {
					if db != nil {
						_ = db.Close()
					}
					t.Fatalf("open: got %v, want ErrCorrupted", err)
				}
			}
		})
	}
}

func TestBadgerWriteFailureIsPermanent(t *testing.T) {
	ctx := context.Background()
	for _, format := range []string{formatValueLogSync, formatWriteRequests, formatMemtableFlush} {
		t.Run(strings.TrimSpace(format), func(t *testing.T) {
			db, err := NewBadger(filepath.Join(t.TempDir(), "data"))
			if err != nil {
				t.Fatalf("NewBadger: %v", err)
			}
			// Badger logs a failed sync and still commits successfully.
			err = db.update(func(txn *badger.Txn) error {
				db.health.Errorf(format, errors.New("injected"))
				return txn.Set([]byte("chunk:a"), []byte("a"))
			})
			if !errors.Is(err, ErrWriteFailed) {
				t.Fatalf("failing write: got %v, want ErrWriteFailed", err)
			}
			operations := map[string]func() error{
				"Put": func() error { return db.Put(ctx, []byte("manifest:a"), []byte("a")) },
				"PutIfNotExists existing": func() error {
					_, err := db.PutIfNotExists(ctx, []byte("chunk:a"), []byte("a"))
					return err
				},
				"Delete":  func() error { return db.Delete(ctx, []byte("chunk:a")) },
				"Restore": func() error { return db.Restore(ctx, strings.NewReader("")) },
				"ReclaimSpace": func() error {
					_, err := db.ReclaimSpace(ctx)
					return err
				},
				"Close": db.Close,
			}
			for _, name := range []string{"Put", "PutIfNotExists existing", "Delete", "Restore", "ReclaimSpace", "Close"} {
				if err := operations[name](); !errors.Is(err, ErrWriteFailed) {
					t.Errorf("%s: got %v, want ErrWriteFailed", name, err)
				}
			}
		})
	}
}

func TestBadgerHealthReportsOnlyWarnings(t *testing.T) {
	var events []string
	health := newBadgerHealth(func(event string) { events = append(events, event) })

	health.Debugf("debug %v", "private")
	health.Infof("info %v", "private")
	health.Warningf(formatFlattenCompaction, "priority", errors.New(nothingToCompactMessage))
	health.Warningf("While running doCompact: %v\n", "private")
	health.Errorf("CHECKSUM_MISMATCH: private/path")

	want := []string{"While running doCompact: %v", checksumMismatchPrefix}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %q, want %q", events, want)
	}
	if err := errors.Join(health.writeFailure(), health.corruption(), health.compactionFailuresSince(0)); err != nil {
		t.Fatalf("benign messages recorded a failure: %v", err)
	}
}

// A Badger upgrade that rewords a message would silently disable its handling.
func TestBadgerClassifiedMessagesExistInPinnedSources(t *testing.T) {
	open := runtime.FuncForPC(reflect.ValueOf(badger.Open).Pointer())
	file, _ := open.FileLine(open.Entry())
	directory := filepath.Dir(file)
	var sources strings.Builder
	paths, err := filepath.Glob(filepath.Join(directory, "*.go"))
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	if len(paths) == 0 {
		t.Skipf("Badger sources unavailable at %q", directory)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		sources.Write(data)
	}
	for _, message := range []string{formatIgnoringTable, formatValueLogSync, formatWriteRequests,
		formatMemtableFlush, formatForcedL0Compaction, formatFlattenCompaction, nothingToCompactMessage,
		formatSkippedKey} {
		if !strings.Contains(sources.String(), strconv.Quote(message)) {
			t.Errorf("Badger sources no longer contain %q", message)
		}
	}
	// Badger splits this format across two literals.
	head, tail, _ := strings.Cut(formatUnreadableValue, " Error:")
	if !strings.Contains(sources.String(), strconv.Quote(head)) || !strings.Contains(sources.String(), strconv.Quote(" Error:"+tail)) {
		t.Errorf("Badger sources no longer contain %q", formatUnreadableValue)
	}
}

func TestBadgerBackupFailsOnUnreadableValue(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	db, err := NewBadger(dir)
	if err != nil {
		t.Fatalf("NewBadger: %v", err)
	}
	if err := db.Put(ctx, []byte("chunk:a"), make([]byte, 4*valueThreshold)); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Reopening starts a new active file, so the first one is not replayed.
	db, err = NewBadger(dir)
	if err != nil {
		t.Fatalf("NewBadger: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := os.Truncate(filepath.Join(dir, "000001.vlog"), 64); err != nil {
		t.Fatalf("Truncate: %v", err)
	}
	db, err = NewBadger(dir)
	if err != nil {
		t.Fatalf("NewBadger: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := db.Backup(ctx, io.Discard); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("Backup: got %v, want ErrCorrupted", err)
	}
}

func TestBadgerReclaimSpaceReportsBadgerMessages(t *testing.T) {
	for _, tc := range []struct {
		name   string
		format string
		args   []any
		want   error
	}{
		{name: "failed level 0 compaction", format: formatForcedL0Compaction,
			args: []any{errors.New("injected")}, want: ErrReclaimIncomplete},
		{name: "partial flatten", format: formatFlattenCompaction,
			args: []any{"priority", errors.New("injected")}, want: ErrReclaimIncomplete},
		{name: "idle flatten worker", format: formatFlattenCompaction,
			args: []any{"priority", errors.New(nothingToCompactMessage)}},
		{name: "ignored table", format: formatIgnoringTable, args: []any{"000001.sst"}, want: ErrCorrupted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := NewBadger(seedStorage(t))
			if err != nil {
				t.Fatalf("NewBadger: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })
			db.open = func(opts badger.Options) (*badger.DB, error) {
				opts.Logger.Warningf(tc.format, tc.args...)
				return badger.Open(opts)
			}
			if _, err := db.ReclaimSpace(context.Background()); !errors.Is(err, tc.want) {
				t.Fatalf("ReclaimSpace: got %v, want %v", err, tc.want)
			}
		})
	}
}

// denyNewFiles makes Badger fail to create tables in dir until restored.
func denyNewFiles(t *testing.T, dir string) (restore func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	restore = func() {
		if err := os.Chmod(dir, 0o700); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Chmod: %v", err)
		}
	}
	t.Cleanup(restore)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	return restore
}

func TestBadgerCloseAbandonsEndlessFlushRetries(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	db, err := NewBadger(dir)
	if err != nil {
		t.Fatalf("NewBadger: %v", err)
	}
	if err := db.Put(ctx, []byte("manifest:a"), []byte("kept")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	restore := denyNewFiles(t, dir)

	closed := make(chan error, 1)
	go func() { closed <- db.Close() }()
	select {
	case err := <-closed:
		if !errors.Is(err, ErrFlushStalled) || !errors.Is(err, ErrWriteFailed) {
			t.Fatalf("Close: got %v, want ErrFlushStalled and ErrWriteFailed", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Close did not return")
	}

	// The background close finishes once space returns and releases the lock.
	restore()
	deadline := time.Now().Add(30 * time.Second)
	for {
		reopened, err := NewBadger(dir)
		if errors.Is(err, ErrAlreadyInUse) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		defer func() {
			if err := reopened.Close(); err != nil {
				t.Errorf("Close reopened: %v", err)
			}
		}()
		if got, err := reopened.Get(ctx, []byte("manifest:a")); err != nil || string(got) != "kept" {
			t.Fatalf("Get after reopen: %q, %v", got, err)
		}
		return
	}
}
