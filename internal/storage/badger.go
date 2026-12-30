package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"

	"github.com/dgraph-io/badger/v4"
)

type Badger struct {
	db            *badger.DB
	directory     string
	directoryLock *directoryLock
	readOnly      bool
	// open is per instance so tests can inject reopen behavior.
	open   func(badger.Options) (*badger.DB, error)
	health *badgerHealth
	// stalled is set once a close is abandoned; db must not be closed again.
	stalled error
}

// Option configures persistent storage.
type Option func(*settings)

type settings struct {
	onWarning func(event string)
}

// WithWarningHandler receives a description of each Badger warning or error,
// without keys, paths, or other arguments. It may be called concurrently and
// must not call storage methods.
func WithWarningHandler(handler func(event string)) Option {
	return func(s *settings) { s.onWarning = handler }
}

const (
	// Values at or above this size live in the value log rather than LSM tables,
	// so compactions rewrite chunk keys and pointers instead of chunk payloads,
	// and deleted payloads can be reclaimed by value-log GC. Repository metadata
	// and small manifests stay inline. Existing repositories remain readable:
	// Badger records each value's placement individually.
	valueThreshold = 1 << 10
	// Value-log GC rewrites whole files and never the active one, so smaller
	// files reclaim space at a finer granularity than Badger's ~1 GiB default.
	// A file must still hold the largest supported chunk (64 MiB).
	valueLogFileSize = 128 << 20
	// Badger retries a failed flush every second.
	flushStallLimit = 3
)

// badgerOptions keeps Badger's other defaults (memtable, caches, compaction).
func badgerOptions(path string, readOnly bool) badger.Options {
	opts := badger.DefaultOptions(path).
		WithSyncWrites(true).
		WithBypassLockGuard(true).
		WithReadOnly(readOnly).
		WithValueThreshold(valueThreshold).
		WithValueLogFileSize(valueLogFileSize)
	opts.Logger = nil // openDB installs badgerHealth, which writes nothing
	return opts
}

// NewBadger opens storage, creating it if needed. It returns ErrCorrupted if any
// table fails verification.
func NewBadger(path string, options ...Option) (*Badger, error) {
	return newBadger(path, false, options)
}

// NewReadOnlyBadger opens existing storage without creating or rewriting files.
func NewReadOnlyBadger(path string, options ...Option) (*Badger, error) {
	return newBadger(path, true, options)
}

func newBadger(path string, readOnly bool, options []Option) (*Badger, error) {
	var config settings
	for _, option := range options {
		option(&config)
	}
	lockDirectory := acquireDirectoryLock
	if readOnly {
		lockDirectory = lockExistingDirectory
	}
	lock, err := lockDirectory(path)
	if err != nil {
		if errors.Is(err, errDirectoryLockHeld) {
			return nil, fmt.Errorf("%w: storage directory %q: %w", ErrAlreadyInUse, path, err)
		}
		return nil, fmt.Errorf("acquire storage directory lock in %q: %w", path, (&Badger{directory: path}).translateError(err))
	}
	b := &Badger{directory: path, directoryLock: lock, readOnly: readOnly, open: badger.Open,
		health: newBadgerHealth(config.onWarning)}
	db, err := b.openDB(badgerOptions(path, readOnly))
	if err != nil {
		releaseErr := b.releaseDirectoryLock()
		translated := b.translateError(err)
		if releaseErr != nil {
			translated = errors.Join(translated, fmt.Errorf("release storage directory lock: %w", releaseErr))
		}
		return nil, translated
	}

	b.db = db
	return b, nil
}

// openDB verifies on-disk tables and opens Badger with the health logger.
func (b *Badger) openDB(opts badger.Options) (*badger.DB, error) {
	opts.Logger = b.health
	if err := verifyTables(opts); err != nil {
		return nil, err
	}
	db, err := b.open(opts)
	if err != nil {
		return nil, err
	}
	// Badger opens without a table it chooses to ignore.
	if corrupt := b.health.corruption(); corrupt != nil {
		return nil, errors.Join(corrupt, b.closeDB(db))
	}
	return db, nil
}

func NewInMemoryBadger() (*Badger, error) {
	b := &Badger{health: newBadgerHealth(nil)}
	opts := badger.DefaultOptions("").WithInMemory(true).WithLogger(b.health)
	db, err := badger.Open(opts)
	if err != nil {
		return nil, b.translateError(err)
	}

	b.db = db
	return b, nil
}

// update runs a write transaction unless an earlier write failed. It checks
// again afterwards because Badger can report success after a failed sync.
func (b *Badger) update(fn func(*badger.Txn) error) error {
	if err := b.health.writeFailure(); err != nil {
		return err
	}
	err := b.db.Update(fn)
	if failure := b.health.writeFailure(); failure != nil {
		return errors.Join(failure, err)
	}
	return err
}

func (b *Badger) Put(ctx context.Context, key, value []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := b.update(func(txn *badger.Txn) error {
		return txn.Set(key, value)
	})
	return b.translateError(err)
}

// PutIfNotExists atomically inserts an absent key. Identical existing bytes are
// an idempotent no-op; different bytes return ErrContentMismatch without writing.
// Optimistic conflicts retry the entire transaction until completion or cancellation.
func (b *Badger) PutIfNotExists(ctx context.Context, key, value []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		var inserted bool
		err := b.update(func(txn *badger.Txn) error {
			item, err := txn.Get(key)
			if err == nil {
				inserted = false
				return item.Value(func(existing []byte) error {
					if !bytes.Equal(existing, value) {
						return ErrContentMismatch
					}
					return nil
				})
			}
			if !errors.Is(err, badger.ErrKeyNotFound) {
				return err
			}
			inserted = true
			return txn.Set(key, value)
		})
		if errors.Is(err, badger.ErrConflict) {
			// Optimistic concurrency conflict: retry so the next attempt reads the newly committed key
			continue
		}
		return inserted && err == nil, b.translateError(err)
	}
}

func (b *Badger) Get(ctx context.Context, key []byte) ([]byte, error) {
	var data []byte
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	err := b.db.View(func(txn *badger.Txn) error {
		item, err := txn.Get(key)
		if err != nil {
			return err
		}
		return item.Value(func(val []byte) error {
			data = append([]byte(nil), val...)
			return nil
		})
	})
	return data, b.translateError(err)
}

func (b *Badger) Exists(ctx context.Context, key []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	err := b.db.View(func(txn *badger.Txn) error {
		_, err := txn.Get(key)
		return err
	})
	if err == badger.ErrKeyNotFound {
		return false, nil
	}
	return err == nil, b.translateError(err)
}

func (b *Badger) Delete(ctx context.Context, key []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := b.update(func(txn *badger.Txn) error {
		return txn.Delete(key)
	})
	return b.translateError(err)
}

func (b *Badger) ListPage(ctx context.Context, prefix, after []byte, limit int) ([]Object, []byte, error) {
	if limit <= 0 {
		return nil, nil, errors.New("list limit must be greater than zero")
	}
	var objects []Object
	var next []byte
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	err := b.db.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = true
		it := txn.NewIterator(opts)
		defer it.Close()
		seek := prefix
		if len(after) > 0 {
			seek = after
		}
		for it.Seek(seek); it.ValidForPrefix(prefix); it.Next() {
			if len(after) > 0 && bytes.Equal(it.Item().Key(), after) {
				continue
			}
			if len(objects) == limit {
				next = append([]byte(nil), objects[len(objects)-1].Key...)
				break
			}
			item := it.Item()
			key := append([]byte(nil), item.Key()...)
			var value []byte
			if err := item.Value(func(data []byte) error {
				value = append([]byte(nil), data...)
				return nil
			}); err != nil {
				return err
			}
			objects = append(objects, Object{Key: key, Value: value})
		}
		return nil
	})
	return objects, next, b.translateError(err)
}

func (b *Badger) ListKeysPage(ctx context.Context, prefix, after []byte, limit int) ([][]byte, []byte, error) {
	if limit <= 0 {
		return nil, nil, errors.New("list limit must be greater than zero")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	var keys [][]byte
	var next []byte
	err := b.db.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()

		seek := prefix
		if len(after) > 0 {
			seek = after
		}
		for it.Seek(seek); it.ValidForPrefix(prefix); it.Next() {
			key := it.Item().Key()
			if len(after) > 0 && bytes.Equal(key, after) {
				continue
			}
			if len(keys) == limit {
				next = append([]byte(nil), keys[len(keys)-1]...)
				break
			}
			keys = append(keys, append([]byte(nil), key...))
		}
		return nil
	})
	return keys, next, b.translateError(err)
}

// Backup streams every key and value. It returns ErrCorrupted, leaving partial
// output, if Badger could not read one.
func (b *Badger) Backup(ctx context.Context, w io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	readFailures := b.health.readFailureCount()
	cw := &contextWriter{ctx, w}
	_, err := b.db.Backup(cw, 0)
	if failure := b.health.readFailuresSince(readFailures); failure != nil {
		return errors.Join(failure, b.translateError(err))
	}
	if err != nil {
		return b.translateError(err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func (b *Badger) Restore(ctx context.Context, r io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.health.writeFailure(); err != nil {
		return err
	}
	// Stop reading as soon as a write fails, before Load fills the memtables.
	cr := &contextReader{ctx: ctx, r: r, check: b.health.writeFailure}
	err := b.db.Load(cr, 16)
	if failure := b.health.writeFailure(); failure != nil {
		return b.translateError(errors.Join(failure, err))
	}
	if err != nil {
		return b.translateError(err)
	}
	return ctx.Err()
}

// closeDB closes db. Badger retries failed memtable flushes forever, so after
// repeated failures the close continues in the background, which releases the
// directory lock if it ever finishes, and ErrFlushStalled is returned.
func (b *Badger) closeDB(db *badger.DB) error {
	if b.stalled != nil {
		return b.stalled
	}
	before := b.health.flushFailureCount()
	done := make(chan error, 1)
	go func() { done <- db.Close() }()
	for {
		select {
		case err := <-done:
			return b.translateError(err)
		case <-b.health.flushFailed:
			if b.health.flushFailureCount()-before < flushStallLimit {
				continue
			}
			lock := b.directoryLock
			b.directoryLock = nil
			b.stalled = ErrFlushStalled
			go func() {
				<-done
				if lock != nil {
					_ = lock.Close() // nobody is left to receive the error
				}
			}()
			return b.stalled
		}
	}
}

// Close returns any earlier write failure even if Badger closes cleanly.
func (b *Badger) Close() error {
	dbErr := b.closeDB(b.db)
	var lockErr error
	if err := b.releaseDirectoryLock(); err != nil {
		lockErr = fmt.Errorf("release storage directory lock: %w", err)
	}
	return errors.Join(b.health.writeFailure(), dbErr, lockErr)
}

func (b *Badger) releaseDirectoryLock() error {
	if b.directoryLock == nil {
		return nil
	}
	lock := b.directoryLock
	b.directoryLock = nil
	return lock.Close()
}

func (b *Badger) translateError(err error) error {
	switch {
	case errors.Is(err, badger.ErrKeyNotFound):
		return ErrNotFound
	case errors.Is(err, badger.ErrDBClosed):
		return ErrClosed
	case errors.Is(err, ErrNoSpace):
		return err
	case errors.Is(err, ErrAlreadyInUse):
		return err
	case errors.Is(err, syscall.ENOSPC):
		if b.directory == "" {
			return fmt.Errorf("%w: %w", ErrNoSpace, err)
		}
		return fmt.Errorf("%w in storage directory %q: %w", ErrNoSpace, b.directory, err)
	default:
		return err
	}
}
