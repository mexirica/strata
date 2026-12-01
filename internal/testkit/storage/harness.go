package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/mexirica/strata/internal/repository"
	objectstorage "github.com/mexirica/strata/internal/storage"
)

type Harness struct {
	path  string
	rules []Rule
	raw   *objectstorage.Badger
	store *FailureStore
}

func NewHarness(path string, rules ...Rule) *Harness {
	return &Harness{
		path:  path,
		rules: cloneRules(rules),
	}
}

func (h *Harness) Open() (*FailureStore, error) {
	if h.raw != nil {
		return nil, errors.New("storage is already open")
	}

	raw, err := objectstorage.NewBadger(h.path)
	if err != nil {
		return nil, fmt.Errorf("open test storage: %w", err)
	}

	h.raw = raw
	h.store = NewFailureStore(raw, h.rules...)
	return h.store, nil
}

// Reopen preserves disk contents and starts fresh operation counters and rules.
func (h *Harness) Reopen() (*FailureStore, error) {
	if err := h.Close(); err != nil {
		return nil, err
	}
	return h.Open()
}

// ReopenRepository closes injected storage and opens the same path without
// injection, validating persisted metadata. The caller owns the returned Repository
// and must close it before reopening the harness. Use Repository.Retrieve, Scrub, and
// RunGC to verify recovery through the production repository boundary.
func (h *Harness) ReopenRepository(ctx context.Context, config repository.Config) (*repository.Repository, error) {
	if err := h.Close(); err != nil {
		return nil, fmt.Errorf("close test storage before repository reopen: %w", err)
	}
	config.DataDir = h.path
	repo, err := repository.Open(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("reopen test repository: %w", err)
	}
	return repo, nil
}

func (h *Harness) Raw() *objectstorage.Badger {
	return h.raw
}

func (h *Harness) Store() *FailureStore {
	return h.store
}

func (h *Harness) Close() error {
	if h.raw == nil {
		return nil
	}

	err := h.raw.Close()
	h.raw = nil
	h.store = nil

	if errors.Is(err, objectstorage.ErrClosed) {
		return nil
	}
	return err
}
