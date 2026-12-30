package storage

import (
	"errors"
	"fmt"
	"os"

	"github.com/dgraph-io/badger/v4"
)

// WithTemporaryObjectStore provides disposable disk-backed scratch space for fn.
// The store is valid only during fn; cleanup errors are joined with its error.
func WithTemporaryObjectStore(fn func(ObjectStorage) error) (err error) {
	dir, err := os.MkdirTemp("", ".strata-inspect-*")
	if err != nil {
		return fmt.Errorf("create temporary inspection directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("remove temporary inspection directory: %w", removeErr))
		}
	}()
	store := &Badger{directory: dir, health: newBadgerHealth(nil)}
	opts := badger.DefaultOptions(dir).WithSyncWrites(false).WithLogger(store.health)
	store.db, err = badger.Open(opts)
	if err != nil {
		return fmt.Errorf("open temporary inspection store: %w", store.translateError(err))
	}
	defer func() {
		if closeErr := store.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close temporary inspection store: %w", closeErr))
		}
	}()
	return fn(store)
}
