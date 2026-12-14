package storage_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"syscall"
	"testing"

	"github.com/mexirica/strata/internal/content/cas"
	"github.com/mexirica/strata/internal/content/chunker"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/content/hasher"
	"github.com/mexirica/strata/internal/repository"
	"github.com/mexirica/strata/internal/storage"
	teststorage "github.com/mexirica/strata/internal/testkit/storage"
)

func TestFailureStore_Operations(t *testing.T) {
	tests := []struct {
		operation teststorage.Operation
		run       func(context.Context, storage.ObjectStorage, []byte) error
	}{
		{teststorage.OpPut, func(ctx context.Context, s storage.ObjectStorage, key []byte) error {
			return s.Put(ctx, key, []byte("new"))
		}},
		{teststorage.OpPutIfNotExists, func(ctx context.Context, s storage.ObjectStorage, key []byte) error {
			_, err := s.PutIfNotExists(ctx, key, []byte("new"))
			return err
		}},
		{teststorage.OpGet, func(ctx context.Context, s storage.ObjectStorage, key []byte) error {
			_, err := s.Get(ctx, key)
			return err
		}},
		{teststorage.OpExists, func(ctx context.Context, s storage.ObjectStorage, key []byte) error {
			_, err := s.Exists(ctx, key)
			return err
		}},
		{teststorage.OpDelete, func(ctx context.Context, s storage.ObjectStorage, key []byte) error {
			return s.Delete(ctx, key)
		}},
		{teststorage.OpListPage, func(ctx context.Context, s storage.ObjectStorage, after []byte) error {
			_, _, err := s.ListPage(ctx, []byte("key:"), after, 1)
			return err
		}},
		{teststorage.OpListKeysPage, func(ctx context.Context, s storage.ObjectStorage, after []byte) error {
			_, _, err := s.ListKeysPage(ctx, []byte("key:"), after, 1)
			return err
		}},
	}
	for _, tc := range tests {
		for _, phase := range []teststorage.Phase{teststorage.Before, teststorage.After} {
			t.Run(string(tc.operation)+"/"+string(phase), func(t *testing.T) {
				ctx := context.Background()
				failOn := []int{2}
				h := teststorage.NewHarness(filepath.Join(t.TempDir(), "db"), teststorage.Rule{
					Operation: tc.operation, FailOn: failOn, Phase: phase,
				})
				failOn[0] = 1
				t.Cleanup(func() {
					if err := h.Close(); err != nil {
						t.Error(err)
					}
				})
				s, err := h.Open()
				if err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"key:a", "key:b", "key:c"} {
					if tc.operation == teststorage.OpPutIfNotExists {
						continue
					}
					if err := h.Raw().Put(ctx, []byte(key), []byte("old")); err != nil {
						t.Fatal(err)
					}
				}
				if err := tc.run(ctx, s, []byte("key:a")); err != nil {
					t.Fatal(err)
				}
				err = tc.run(ctx, s, []byte("key:b"))
				var injected *teststorage.InjectedError
				if !errors.Is(err, teststorage.ErrInjectedFailure) || !errors.As(err, &injected) {
					t.Fatalf("expected typed injected error, got %v", err)
				}
				if injected.Operation != tc.operation || injected.Call != 2 || injected.Phase != phase {
					t.Fatalf("unexpected injection: %+v", injected)
				}
				if err := tc.run(ctx, s, []byte("key:c")); err != nil {
					t.Fatalf("third call: %v", err)
				}
				if s.Calls(tc.operation) != 3 {
					t.Fatalf("unexpected call count: %d", s.Calls(tc.operation))
				}
				if _, err := h.Reopen(); err != nil {
					t.Fatal(err)
				}
				first, firstErr := h.Raw().Get(ctx, []byte("key:a"))
				if tc.operation == teststorage.OpDelete {
					if !errors.Is(firstErr, storage.ErrNotFound) {
						t.Fatalf("earlier deletion lost: %v", firstErr)
					}
				} else {
					want := "old"
					if tc.operation == teststorage.OpPut || tc.operation == teststorage.OpPutIfNotExists {
						want = "new"
					}
					if firstErr != nil || string(first) != want {
						t.Fatalf("earlier state lost: %q, %v", first, firstErr)
					}
				}
				value, err := h.Raw().Get(ctx, []byte("key:b"))
				switch tc.operation {
				case teststorage.OpPut, teststorage.OpPutIfNotExists:
					if phase == teststorage.After {
						if err != nil || string(value) != "new" {
							t.Fatalf("committed write: %q, %v", value, err)
						}
					} else if tc.operation == teststorage.OpPutIfNotExists {
						if !errors.Is(err, storage.ErrNotFound) {
							t.Fatalf("unexpected write: %v", err)
						}
					} else if err != nil || string(value) != "old" {
						t.Fatalf("pre-write state: %q, %v", value, err)
					}
				case teststorage.OpDelete:
					if phase == teststorage.After {
						if !errors.Is(err, storage.ErrNotFound) {
							t.Fatalf("delete not persisted: %v", err)
						}
					} else if err != nil || string(value) != "old" {
						t.Fatalf("unexpected deletion: %q, %v", value, err)
					}
				default:
					if err != nil || string(value) != "old" {
						t.Fatalf("read changed state: %q, %v", value, err)
					}
				}
			})
		}
	}
}

func TestFailureStore_Close(t *testing.T) {
	for _, phase := range []teststorage.Phase{teststorage.Before, teststorage.After} {
		t.Run(string(phase), func(t *testing.T) {
			raw, err := storage.NewInMemoryBadger()
			if err != nil {
				t.Fatal(err)
			}
			s := teststorage.NewFailureStore(raw, teststorage.Rule{Operation: teststorage.OpClose, FailOn: []int{1}, Phase: phase})
			if err := s.Close(); !errors.Is(err, teststorage.ErrInjectedFailure) {
				t.Fatalf("Close: %v", err)
			}
			err = raw.Put(context.Background(), []byte("key"), []byte("value"))
			if phase == teststorage.After {
				if !errors.Is(err, storage.ErrClosed) {
					t.Fatalf("backend still open: %v", err)
				}
			} else {
				defer raw.Close()
				if err != nil {
					t.Fatalf("backend closed before injection: %v", err)
				}
			}
		})
	}
}

func TestFailureStore_NoSpaceCloseRecovery(t *testing.T) {
	for _, phase := range []teststorage.Phase{teststorage.Before, teststorage.After} {
		t.Run(string(phase), func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "db")
			cfg := repository.Config{
				DataDir:                  path,
				HashAlgorithm:            cid.AlgBlake3,
				MaxFileSize:              4096,
				MaxChunks:                64,
				MaxNameBytes:             128,
				MaxConcurrentIngestions:  4,
				MaxConcurrentMaintenance: 1,
			}
			node, err := repository.Init(ctx, repository.InitConfig{Config: cfg, Chunking: chunker.Config{Algorithm: chunker.FastCDC, MinSize: 64, NormalSize: 128, MaxSize: 256}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if node != nil {
					if err := node.Close(); err != nil {
						t.Error(err)
					}
				}
			})
			payload := []byte("content survives an injected close failure")
			manifestCID, err := node.Store(ctx, "retained", bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			if err := node.Close(); err != nil {
				t.Fatal(err)
			}
			cause := fmt.Errorf("sync: %w", syscall.ENOSPC)
			harness := teststorage.NewHarness(path, teststorage.Rule{Operation: teststorage.OpClose, FailOn: []int{1}, Phase: phase, Cause: cause})
			t.Cleanup(func() {
				if err := harness.Close(); err != nil {
					t.Error(err)
				}
			})
			injected, err := harness.Open()
			if err != nil {
				t.Fatal(err)
			}
			err = injected.Close()
			var failure *teststorage.InjectedError
			if !errors.Is(err, syscall.ENOSPC) || !errors.Is(err, teststorage.ErrInjectedFailure) || !errors.Is(err, cause) || !errors.As(err, &failure) || failure.Phase != phase {
				t.Fatalf("close error lost cause or phase: %v", err)
			}
			// ReopenRepository also closes the raw backend left open by Before.
			node, err = harness.ReopenRepository(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			reader, _, err := node.Retrieve(ctx, manifestCID)
			if err != nil {
				t.Fatal(err)
			}
			actual, readErr := io.ReadAll(reader)
			closeErr := reader.Close()
			if readErr != nil || closeErr != nil || !bytes.Equal(actual, payload) {
				t.Fatalf("retrieve: %q, %v, %v", actual, readErr, closeErr)
			}
			issues, err := node.Scrub(ctx)
			if err != nil || len(issues) != 0 {
				t.Fatalf("scrub: %v, %v", issues, err)
			}
			for _, dryRun := range []bool{true, false} {
				report, err := node.RunGC(ctx, dryRun)
				if err != nil || report.ChunksDeleted != 0 {
					t.Fatalf("gc: %+v, %v", report, err)
				}
			}
			retried, err := node.Store(ctx, "retained", bytes.NewReader(payload))
			if err != nil || retried != manifestCID {
				t.Fatalf("retry: %v, %v", retried, err)
			}
		})
	}
}

func TestFailureStore_BackendErrorsTakePrecedence(t *testing.T) {
	raw, err := storage.NewInMemoryBadger()
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	ctx := context.Background()
	if err := raw.Put(ctx, []byte("key"), []byte("original")); err != nil {
		t.Fatal(err)
	}
	s := teststorage.NewFailureStore(raw,
		teststorage.Rule{Operation: teststorage.OpGet, Every: 1, Phase: teststorage.After, Cause: syscall.ENOSPC},
		teststorage.Rule{Operation: teststorage.OpPutIfNotExists, Every: 1, Phase: teststorage.After, Cause: syscall.ENOSPC},
	)
	if _, err := s.Get(ctx, []byte("missing")); !errors.Is(err, storage.ErrNotFound) || errors.Is(err, teststorage.ErrInjectedFailure) || errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("domain error replaced: %v", err)
	}
	if _, err := s.PutIfNotExists(ctx, []byte("key"), []byte("different")); !errors.Is(err, storage.ErrContentMismatch) || errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("domain error replaced: %v", err)
	}
}

func TestFailureStore_RulesAreIndependentAndConcurrent(t *testing.T) {
	for _, once := range []bool{false, true} {
		t.Run(fmt.Sprintf("once=%t", once), func(t *testing.T) {
			raw, err := storage.NewInMemoryBadger()
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			calls := []int{2}
			rules := []teststorage.Rule{{Operation: teststorage.OpPut, FailOn: calls, Every: 3, Phase: teststorage.Before, Once: once}}
			s := teststorage.NewFailureStore(raw, rules...)
			calls[0] = 1
			rules[0].Every = 1
			failures := make(chan error, 12)
			var wg sync.WaitGroup
			for i := 0; i < 12; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					failures <- s.Put(context.Background(), fmt.Appendf(nil, "key:%d", i), []byte("value"))
				}(i)
			}
			wg.Wait()
			close(failures)
			count := 0
			for err := range failures {
				if errors.Is(err, teststorage.ErrInjectedFailure) {
					var injected *teststorage.InjectedError
					if !errors.As(err, &injected) || (injected.Call != 2 && injected.Call%3 != 0) {
						t.Fatalf("caller mutation changed the rule: %v", err)
					}
					count++
				} else if err != nil {
					t.Fatal(err)
				}
			}
			want := 5
			if once {
				want = 1
			}
			if count != want {
				t.Fatalf("injected %d failures, want %d", count, want)
			}
		})
	}
}

func TestHarness_ReopenRepositoryRetrievesScrubsAndCollects(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	config := repository.Config{
		DataDir:                  path,
		HashAlgorithm:            cid.AlgBlake3,
		MaxFileSize:              512,
		MaxChunks:                8,
		MaxNameBytes:             128,
		MaxConcurrentIngestions:  4,
		MaxConcurrentMaintenance: 1,
	}
	node, err := repository.Init(ctx, repository.InitConfig{Config: config, Chunking: chunker.Config{
		Algorithm: chunker.FastCDC, MinSize: 64, NormalSize: 128, MaxSize: 256,
	}})
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("retained file")
	manifest, err := node.Store(ctx, "retained", bytes.NewReader(payload))
	closeErr := node.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}

	h := teststorage.NewHarness(path, teststorage.Rule{Operation: teststorage.OpPutIfNotExists, FailOn: []int{1}, Phase: teststorage.After})
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	s, err := h.Open()
	if err != nil {
		t.Fatal(err)
	}
	orphan := []byte("orphan from failed write")
	hash := hasher.NewBlake3Hasher()
	chunks, err := cas.NewCAS(s, hash, cas.Config{MaxObjectSize: 256})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chunks.Put(ctx, orphan); !errors.Is(err, teststorage.ErrInjectedFailure) {
		t.Fatalf("Put: %v", err)
	}
	orphanKey := append([]byte("chunk:"), hash.Hash(orphan).Bytes()...)
	if value, err := h.Raw().Get(ctx, orphanKey); err != nil || !bytes.Equal(value, orphan) {
		t.Fatalf("inspect committed orphan: %q, %v", value, err)
	}

	node, err = h.ReopenRepository(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	reader, _, err := node.Retrieve(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := io.ReadAll(reader)
	closeErr = reader.Close()
	if err != nil || closeErr != nil || !bytes.Equal(recovered, payload) {
		t.Fatalf("retrieve: %q, %v, close: %v", recovered, err, closeErr)
	}
	issues, err := node.Scrub(ctx)
	if err != nil || len(issues) != 0 {
		t.Fatalf("scrub: %+v, %v", issues, err)
	}
	report, err := node.RunGC(ctx, true)
	if err != nil || report.ChunksDeleted != 1 {
		t.Fatalf("dry GC: %+v, %v", report, err)
	}
	report, err = node.RunGC(ctx, false)
	if err != nil || report.ChunksDeleted != 1 {
		t.Fatalf("GC: %+v, %v", report, err)
	}
	if err := node.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Reopen(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Raw().Get(ctx, orphanKey); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("orphan survived GC: %v", err)
	}
	if _, err := h.Raw().Get(ctx, append([]byte("chunk:"), hash.Hash(payload).Bytes()...)); err != nil {
		t.Fatalf("reachable chunk removed: %v", err)
	}
}

func TestFailureStore_PutFailsOnSecondCall(t *testing.T) {
	raw, err := storage.NewInMemoryBadger()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })

	store := teststorage.NewFailureStore(raw, teststorage.Rule{
		Operation: teststorage.OpPut,
		FailOn:    []int{2},
		Phase:     teststorage.Before,
	})

	ctx := context.Background()

	if err := store.Put(ctx, []byte("a"), []byte("1")); err != nil {
		t.Fatalf("first Put: %v", err)
	}

	err = store.Put(ctx, []byte("b"), []byte("2"))
	if !errors.Is(err, teststorage.ErrInjectedFailure) {
		t.Fatalf("expected injected failure, got %v", err)
	}

	var injected *teststorage.InjectedError
	if !errors.As(err, &injected) {
		t.Fatalf("expected InjectedError, got %T", err)
	}
	if injected.Call != 2 || injected.Phase != teststorage.Before {
		t.Fatalf("unexpected failure: %+v", injected)
	}
}

func TestFailureStore_ReopenPreservesWriteBeforeAfterFailure(t *testing.T) {
	harness := teststorage.NewHarness(
		filepath.Join(t.TempDir(), "badger"),
		teststorage.Rule{
			Operation: teststorage.OpPut,
			FailOn:    []int{1},
			Phase:     teststorage.After,
			Once:      true,
		},
	)
	t.Cleanup(func() { _ = harness.Close() })

	store, err := harness.Open()
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	err = store.Put(ctx, []byte("key"), []byte("value"))
	if !errors.Is(err, teststorage.ErrInjectedFailure) {
		t.Fatalf("expected injected failure, got %v", err)
	}

	store, err = harness.Reopen()
	if err != nil {
		t.Fatal(err)
	}

	value, err := store.Get(ctx, []byte("key"))
	if err != nil {
		t.Fatal(err)
	}
	if string(value) != "value" {
		t.Fatalf("got %q", value)
	}
	if err := store.Put(ctx, []byte("key"), []byte("value")); !errors.Is(err, teststorage.ErrInjectedFailure) {
		t.Fatalf("reopen did not reset the once rule: %v", err)
	}
}
