package file_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/mexirica/strata/internal/content/cas"
	"github.com/mexirica/strata/internal/content/chunker"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/content/hasher"
	"github.com/mexirica/strata/internal/file"
	"github.com/mexirica/strata/internal/repository"
	"github.com/mexirica/strata/internal/storage"
	teststorage "github.com/mexirica/strata/internal/testkit/storage"
)

type failedStoreReader struct {
	err error
}

func (r failedStoreReader) Read([]byte) (int, error) { return 0, r.err }

func TestFileService_StoreFailureRecovery(t *testing.T) {
	ctx := context.Background()
	chunking := chunker.Config{Algorithm: chunker.FastCDC, MinSize: 64, NormalSize: 128, MaxSize: 256}
	cdc, err := chunker.NewCDC(chunking)
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 1024)
	if _, err := rand.New(rand.NewSource(4)).Read(payload); err != nil {
		t.Fatal(err)
	}
	var split [][]byte
	if err := cdc.Split(ctx, bytes.NewReader(payload), func(chunk []byte) error {
		split = append(split, bytes.Clone(chunk))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(split) < 3 {
		t.Fatal("fixture must have at least three chunks")
	}
	readErr := errors.New("source read failed")
	tests := []struct {
		name              string
		readBytes         int
		maxChunks         int
		writeCall         int
		phase             teststorage.Phase
		wantErr           error
		manifestCommitted bool
		cause             error
	}{
		{name: "read before chunks", readBytes: 0, wantErr: readErr},
		{name: "read after chunks", readBytes: 768, wantErr: readErr},
		{name: "chunk count limit", readBytes: -1, maxChunks: 2, wantErr: file.ErrTooManyChunks},
		{name: "first chunk before write", readBytes: -1, writeCall: 1, phase: teststorage.Before, wantErr: teststorage.ErrInjectedFailure},
		{name: "first shared chunk after write", readBytes: -1, writeCall: 1, phase: teststorage.After, wantErr: teststorage.ErrInjectedFailure},
		{name: "later chunk before write", readBytes: -1, writeCall: 3, phase: teststorage.Before, wantErr: teststorage.ErrInjectedFailure},
		{name: "later chunk after write", readBytes: -1, writeCall: 3, phase: teststorage.After, wantErr: teststorage.ErrInjectedFailure},
		{name: "manifest before write", readBytes: -1, writeCall: len(split) + 1, phase: teststorage.Before, wantErr: teststorage.ErrInjectedFailure},
		{name: "manifest after write", readBytes: -1, writeCall: len(split) + 1, phase: teststorage.After, wantErr: teststorage.ErrInjectedFailure, manifestCommitted: true},
		{name: "no space first chunk", readBytes: -1, writeCall: 1, phase: teststorage.Before, wantErr: syscall.ENOSPC, cause: syscall.ENOSPC},
		{name: "no space later chunk before write", readBytes: -1, writeCall: 3, phase: teststorage.Before, wantErr: syscall.ENOSPC, cause: syscall.ENOSPC},
		{name: "no space later chunk after write", readBytes: -1, writeCall: 3, phase: teststorage.After, wantErr: syscall.ENOSPC, cause: syscall.ENOSPC},
		{name: "no space manifest before commit", readBytes: -1, writeCall: len(split) + 1, phase: teststorage.Before, wantErr: syscall.ENOSPC, cause: syscall.ENOSPC},
		{name: "no space manifest after commit", readBytes: -1, writeCall: len(split) + 1, phase: teststorage.After, wantErr: syscall.ENOSPC, cause: syscall.ENOSPC, manifestCommitted: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, recovery := range []string{"collect then retry", "retry without cleanup"} {
				t.Run(recovery, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "db")
					config := repository.Config{
						DataDir:                  path,
						HashAlgorithm:            cid.AlgBlake3,
						MaxFileSize:              4096,
						MaxChunks:                64,
						MaxNameBytes:             128,
						MaxConcurrentIngestions:  4,
						MaxConcurrentMaintenance: 1,
					}
					node, err := repository.Init(ctx, repository.InitConfig{Config: config, Chunking: chunking})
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
					// Retain a chunk that the interrupted store also attempts to write.
					retainedCID, err := node.Store(ctx, "retained", bytes.NewReader(split[0]))
					if err != nil {
						t.Fatal(err)
					}
					if err := node.Close(); err != nil {
						t.Fatal(err)
					}
					var rules []teststorage.Rule
					if tc.writeCall > 0 {
						rules = append(rules, teststorage.Rule{
							Operation: teststorage.OpPutIfNotExists, FailOn: []int{tc.writeCall}, Phase: tc.phase, Once: true, Cause: tc.cause,
						})
					}
					harness := teststorage.NewHarness(path, rules...)
					t.Cleanup(func() {
						if err := harness.Close(); err != nil {
							t.Error(err)
						}
					})
					injected, err := harness.Open()
					if err != nil {
						t.Fatal(err)
					}
					hash := hasher.NewBlake3Hasher()
					chunks, err := cas.NewCAS(injected, hash, cas.Config{MaxObjectSize: 256})
					if err != nil {
						t.Fatal(err)
					}
					manifests, err := file.NewManifestStore(injected, hash, file.ManifestConfig{
						MaxManifestSize: 4096, MaxNameBytes: 128, MaxChunks: 64, MaxPageSize: 1000,
					})
					if err != nil {
						t.Fatal(err)
					}
					limits := file.Config{MaxFileSize: 4096, MaxChunks: 64, MaxNameBytes: 128}
					if tc.maxChunks > 0 {
						limits.MaxChunks = tc.maxChunks
					}
					service, err := file.NewFileService(cdc, chunks, manifests, limits)
					if err != nil {
						t.Fatal(err)
					}
					var source io.Reader = bytes.NewReader(payload)
					if tc.readBytes >= 0 {
						source = io.MultiReader(bytes.NewReader(payload[:tc.readBytes]), failedStoreReader{err: readErr})
					}
					failedCID, err := service.Store(ctx, "interrupted", source)
					if !errors.Is(err, tc.wantErr) || failedCID != (cid.CID{}) {
						t.Fatalf("Store: CID=%v, err=%v, want zero CID and %v", failedCID, err, tc.wantErr)
					}
					if tc.writeCall > 0 {
						var failure *teststorage.InjectedError
						if !errors.As(err, &failure) || failure.Call != tc.writeCall || failure.Phase != tc.phase {
							t.Fatalf("wrong injection point: %v", err)
						}
					}

					// Inspect without injection, then reopen through the production facade.
					rawChunks, err := cas.NewCAS(harness.Raw(), hash, cas.Config{MaxObjectSize: 256})
					if err != nil {
						t.Fatal(err)
					}
					before, next, err := rawChunks.ListChunks(ctx, nil, 1000)
					if err != nil || next != nil {
						t.Fatalf("list persisted chunks: %v, %v", next, err)
					}
					sharedCID := hash.Hash(split[0])
					persisted := make(map[cid.CID]bool)
					for _, chunkCID := range before {
						persisted[chunkCID] = true
					}
					if !persisted[sharedCID] {
						t.Fatal("failure rolled back shared content")
					}
					if tc.writeCall > 0 {
						written := tc.writeCall - 1
						if tc.phase == teststorage.After {
							written++
						}
						written = min(written, len(split))
						for i, chunk := range split {
							want := i < written || i == 0
							if persisted[hash.Hash(chunk)] != want {
								t.Fatalf("chunk %d persistence=%v, want %v", i, persisted[hash.Hash(chunk)], want)
							}
						}
					}
					node, err = harness.ReopenRepository(ctx, config)
					if err != nil {
						t.Fatal(err)
					}
					listed, cursor, err := node.List(ctx, nil, 1000)
					wantManifests := 1
					if tc.manifestCommitted {
						wantManifests++
					}
					if err != nil || cursor != nil || len(listed) != wantManifests {
						t.Fatalf("published manifests: %d, cursor=%v, err=%v; want %d", len(listed), cursor, err, wantManifests)
					}
					for _, stored := range listed {
						want := split[0]
						if stored.CID != retainedCID {
							if stored.Manifest.Name != "interrupted" {
								t.Fatalf("unexpected manifest: %+v", stored)
							}
							want = payload
						}
						assertRecoveredFile(t, node, stored.CID, want)
					}
					issues, err := node.Scrub(ctx)
					if err != nil || len(issues) != 0 {
						t.Fatalf("scrub after failure: %+v, %v", issues, err)
					}
					wantOrphans := len(before) - 1
					if tc.manifestCommitted {
						wantOrphans = 0
					}
					if (tc.name == "read after chunks" || tc.maxChunks > 0) && wantOrphans == 0 {
						t.Fatal("fixture did not leave orphan chunks")
					}
					gcModes := []bool{true}
					if recovery == "collect then retry" {
						gcModes = append(gcModes, false)
					}
					for _, dryRun := range gcModes {
						report, err := node.RunGC(ctx, dryRun)
						if err != nil || report.ChunksDeleted != wantOrphans || report.ChunksScanned != len(before) || report.ManifestsScanned != wantManifests || report.ChunksReferenced != len(before)-wantOrphans {
							t.Fatalf("GC dryRun=%v: %+v, %v; want %d orphans", dryRun, report, err, wantOrphans)
						}
					}
					assertRecoveredFile(t, node, retainedCID, split[0])
					if recovery == "collect then retry" {
						report, err := node.RunGC(ctx, false)
						if err != nil || report.ChunksDeleted != 0 || report.ChunksScanned != len(before)-wantOrphans {
							t.Fatalf("GC left orphans or removed reachable chunks: %+v, %v", report, err)
						}
					}
					if err := node.Close(); err != nil {
						t.Fatal(err)
					}
					if _, err := harness.Reopen(); err != nil {
						t.Fatal(err)
					}
					for _, chunkCID := range before {
						key := append([]byte("chunk:"), chunkCID.Bytes()...)
						value, err := harness.Raw().Get(ctx, key)
						wantRemoved := recovery == "collect then retry" && !tc.manifestCommitted && chunkCID != sharedCID
						if wantRemoved {
							if !errors.Is(err, storage.ErrNotFound) {
								t.Fatalf("orphan %v survived GC: %v", chunkCID, err)
							}
						} else if err != nil || hash.Hash(value) != chunkCID {
							t.Fatalf("chunk %v unexpectedly removed or corrupted: %v", chunkCID, err)
						}
					}
					node, err = harness.ReopenRepository(ctx, config)
					if err != nil {
						t.Fatal(err)
					}
					retryCID, err := node.Store(ctx, "interrupted", bytes.NewReader(payload))
					if err != nil {
						t.Fatalf("retry: %v", err)
					}
					againCID, err := node.Store(ctx, "interrupted", bytes.NewReader(payload))
					if err != nil || againCID != retryCID {
						t.Fatalf("duplicate retry: %v, %v; want %v", againCID, err, retryCID)
					}
					assertRecoveredFile(t, node, retryCID, payload)
					report, err := node.RunGC(ctx, false)
					if err != nil || report.ChunksDeleted != 0 || report.ChunksScanned != len(split) || report.ManifestsScanned != 2 {
						t.Fatalf("retry duplicated content: %+v, %v", report, err)
					}
					if err := node.Close(); err != nil {
						t.Fatal(err)
					}
					node, err = repository.Open(ctx, config)
					if err != nil {
						t.Fatal(err)
					}
					assertRecoveredFile(t, node, retainedCID, split[0])
					assertRecoveredFile(t, node, retryCID, payload)
				})
			}
		})
	}
}

func assertRecoveredFile(t *testing.T, repo *repository.Repository, manifestCID cid.CID, want []byte) {
	t.Helper()
	reader, _, err := repo.Retrieve(context.Background(), manifestCID)
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil || !bytes.Equal(got, want) {
		t.Fatalf("retrieve: %d bytes, read=%v, close=%v; want %d matching bytes", len(got), readErr, closeErr, len(want))
	}
}
