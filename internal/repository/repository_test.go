package repository_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mexirica/strata/internal/content/chunker"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/file"
	"github.com/mexirica/strata/internal/maintenance"
	"github.com/mexirica/strata/internal/repository"
	"github.com/mexirica/strata/internal/repository/metadata"
	"github.com/mexirica/strata/internal/storage"
)

func validConfig(dataDir string) repository.Config {
	return repository.Config{
		DataDir:                  dataDir,
		HashAlgorithm:            cid.AlgBlake3,
		MaxFileSize:              512,
		MaxChunks:                8,
		MaxNameBytes:             128,
		MaxConcurrentIngestions:  4,
		MaxConcurrentMaintenance: 1,
	}
}

func validInitConfig(dataDir string) repository.InitConfig {
	return repository.InitConfig{
		Config: validConfig(dataDir),
		Chunking: chunker.Config{
			Algorithm:  chunker.FastCDC,
			MinSize:    64,
			NormalSize: 128,
			MaxSize:    256,
		},
	}
}

func TestOpen_RejectsIncompatibleConfigBeforeOpeningStorage(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "must-not-exist")
	config := validConfig(dataDir)
	config.MaxChunks = 0
	if _, err := repository.Open(context.Background(), config); !errors.Is(err, repository.ErrInvalidConfig) {
		t.Fatalf("Open returned %v, want ErrInvalidConfig", err)
	}
	if _, err := os.Stat(dataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid config touched data directory: %v", err)
	}
}

func TestRestoreAndValidate_RoundTrip(t *testing.T) {
	ctx := context.Background()
	sourceDir := filepath.Join(t.TempDir(), "source")
	source, err := repository.Init(ctx, validInitConfig(sourceDir))
	if err != nil {
		t.Fatalf("Init source: %v", err)
	}
	t.Cleanup(func() { _ = source.Close() })

	content := bytes.Repeat([]byte("restore"), 32)
	manifestCID, err := source.Store(ctx, "input.bin", bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Store source: %v", err)
	}
	var backup bytes.Buffer
	if err := source.Backup(ctx, &backup); err != nil {
		t.Fatalf("Backup source: %v", err)
	}
	if err := source.Close(); err != nil {
		t.Fatalf("Close source: %v", err)
	}

	destinationDir := filepath.Join(t.TempDir(), "destination")
	destinationConfig := validConfig(destinationDir)
	if err := repository.RestoreAndValidate(ctx, destinationConfig, bytes.NewReader(backup.Bytes())); err != nil {
		t.Fatalf("RestoreAndValidate: %v", err)
	}

	destination, err := repository.Open(ctx, destinationConfig)
	if err != nil {
		t.Fatalf("Open destination: %v", err)
	}
	t.Cleanup(func() { _ = destination.Close() })
	reader, _, err := destination.Retrieve(ctx, manifestCID)
	if err != nil {
		t.Fatalf("Retrieve destination: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	retrieved, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("Read restored content: %v", err)
	}
	if !bytes.Equal(retrieved, content) {
		t.Fatalf("restored content mismatch: got %d bytes want %d", len(retrieved), len(content))
	}
}

func TestRestoreAndValidate_RejectsInvalidBackup(t *testing.T) {
	ctx := context.Background()
	sourceDir := filepath.Join(t.TempDir(), "source")
	source, err := repository.Init(ctx, validInitConfig(sourceDir))
	if err != nil {
		t.Fatalf("Init source: %v", err)
	}
	t.Cleanup(func() { _ = source.Close() })
	if _, err := source.Store(ctx, "input.bin", bytes.NewReader(bytes.Repeat([]byte("restore"), 32))); err != nil {
		t.Fatalf("Store source: %v", err)
	}
	var backup bytes.Buffer
	if err := source.Backup(ctx, &backup); err != nil {
		t.Fatalf("Backup source: %v", err)
	}
	if err := source.Close(); err != nil {
		t.Fatalf("Close source: %v", err)
	}
	data := backup.Bytes()
	truncated := append([]byte(nil), data[:len(data)-1]...)

	destinationConfig := validConfig(filepath.Join(t.TempDir(), "destination"))
	err = repository.RestoreAndValidate(ctx, destinationConfig, bytes.NewReader(truncated))
	if err == nil || !strings.Contains(err.Error(), "load repository backup") {
		t.Fatalf("RestoreAndValidate error = %v, want backup load failure", err)
	}
}

func TestRestoreAndValidate_PreservesIntegrityIssueDetails(t *testing.T) {
	ctx := context.Background()
	sourceDir := filepath.Join(t.TempDir(), "source")
	source, err := repository.Init(ctx, validInitConfig(sourceDir))
	if err != nil {
		t.Fatalf("Init source: %v", err)
	}

	content := bytes.Repeat([]byte("missing"), 32)
	manifestCID, err := source.Store(ctx, "missing.bin", bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Store source: %v", err)
	}
	reader, _, err := source.Retrieve(ctx, manifestCID)
	if err != nil {
		t.Fatalf("Retrieve source chunk: %v", err)
	}
	if _, err := io.ReadAll(reader); err != nil {
		t.Fatalf("read source chunk: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close source reader: %v", err)
	}
	if err := source.Close(); err != nil {
		t.Fatalf("Close source: %v", err)
	}

	db, err := storage.NewBadger(sourceDir)
	if err != nil {
		t.Fatalf("open source storage: %v", err)
	}
	var deletedChunks int
	var after []byte
	for {
		keys, next, err := db.ListKeysPage(ctx, []byte("chunk:"), after, 100)
		if err != nil {
			t.Fatalf("list source chunks: %v", err)
		}
		for _, key := range keys {
			deleteErr := db.Delete(ctx, key)
			if deleteErr != nil {
				t.Fatalf("delete source chunk: %v", deleteErr)
			}
			deletedChunks++
		}
		if next == nil {
			break
		}
		after = next
	}
	if deletedChunks == 0 {
		t.Fatal("source repository has no chunks to delete")
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close source storage: %v", err)
	}

	source, err = repository.Open(ctx, validConfig(sourceDir))
	if err != nil {
		t.Fatalf("Open corrupted source: %v", err)
	}
	t.Cleanup(func() { _ = source.Close() })
	var backup bytes.Buffer
	if err := source.Backup(ctx, &backup); err != nil {
		t.Fatalf("Backup corrupted source: %v", err)
	}
	if err := source.Close(); err != nil {
		t.Fatalf("Close corrupted source: %v", err)
	}

	destinationConfig := validConfig(filepath.Join(t.TempDir(), "destination"))
	err = repository.RestoreAndValidate(ctx, destinationConfig, bytes.NewReader(backup.Bytes()))
	var integrityErr *repository.RestoreIntegrityError
	if !errors.As(err, &integrityErr) {
		t.Fatalf("RestoreAndValidate error = %v, want *RestoreIntegrityError", err)
	}
	if len(integrityErr.Issues) == 0 {
		t.Fatal("RestoreIntegrityError has no issues")
	}
	first := integrityErr.Issues[0]
	if first.Kind != maintenance.IssueMissingChunk {
		t.Fatalf("first issue kind = %v, want missing_chunk", first.Kind)
	}
	if first.ManifestCID == nil || first.ChunkCID == nil {
		t.Fatalf("first issue CIDs = manifest %v chunk %v, want both set", first.ManifestCID, first.ChunkCID)
	}
	if !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("RestoreAndValidate error = %v, want storage.ErrNotFound", err)
	}
	for _, detail := range []string{"kind=missing_chunk", "manifest=", "chunk=", "error="} {
		if !strings.Contains(err.Error(), detail) {
			t.Errorf("RestoreAndValidate error %q does not contain %q", err, detail)
		}
	}
}

func TestInit_RejectsLegacyRepositoryAndClosesStorage(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	db, err := storage.NewBadger(dataDir)
	if err != nil {
		t.Fatalf("NewBadger: %v", err)
	}
	if err := db.Put(ctx, []byte("chunk:legacy"), []byte("data")); err != nil {
		t.Fatalf("seed legacy object: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close seeded storage: %v", err)
	}

	if _, err := repository.Init(ctx, validInitConfig(dataDir)); !errors.Is(err, metadata.ErrLegacyRepository) {
		t.Fatalf("Init returned %v, want ErrLegacyRepository", err)
	}

	reopened, err := storage.NewBadger(dataDir)
	if err != nil {
		t.Fatalf("storage remained locked after Init failed: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened storage: %v", err)
	}
}

func TestInitRejectsIncompatiblePersistedChunking(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	n, err := repository.Init(ctx, validInitConfig(dataDir))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("close initialized node: %v", err)
	}

	changed := validInitConfig(dataDir)
	changed.Chunking.NormalSize = 256
	changed.Chunking.MaxSize = 512
	_, err = repository.Init(ctx, changed)
	if !errors.Is(err, metadata.ErrIncompatibleRepository) {
		t.Fatalf("Init returned %v, want ErrIncompatibleRepository", err)
	}
	if !strings.Contains(err.Error(), "chunking:") || !strings.Contains(err.Error(), "repository=") || !strings.Contains(err.Error(), "requested=") {
		t.Fatalf("incompatibility error does not identify chunking values: %v", err)
	}
}

func TestRepeatedInitReportsChunkingMismatchBeforeRequestedWriteLimits(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	initial := validInitConfig(dataDir)
	initial.Chunking.MinSize = 512
	initial.Chunking.NormalSize = 1024
	initial.Chunking.MaxSize = 2048
	initial.MaxChunks = 1
	initial.MaxFileSize = 512
	n, err := repository.Init(ctx, initial)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	repeated := validInitConfig(dataDir)
	repeated.MaxChunks = 1
	repeated.MaxFileSize = 512
	_, err = repository.Init(ctx, repeated)
	if !errors.Is(err, metadata.ErrIncompatibleRepository) {
		t.Fatalf("repeated Init returned %v, want ErrIncompatibleRepository", err)
	}
	if errors.Is(err, repository.ErrInvalidConfig) {
		t.Fatalf("repeated Init masked chunking mismatch with invalid config: %v", err)
	}
}

func TestOpenUsesPersistedChunkingAndReadsOldCIDAlgorithm(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	n, err := repository.Init(ctx, validInitConfig(dataDir))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	content := bytes.Repeat([]byte("strata"), 40)
	oldCID, err := n.Store(ctx, "old.bin", bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Store with BLAKE3: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("close initialized node: %v", err)
	}

	openConfig := validConfig(dataDir)
	openConfig.HashAlgorithm = cid.AlgSHA256
	reopened, err := repository.Open(ctx, openConfig)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	reader, _, err := reopened.Retrieve(ctx, oldCID)
	if err != nil {
		t.Fatalf("Retrieve old CID: %v", err)
	}
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll old CID: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close reader: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatal("reopened node returned different content")
	}
	newCID, err := reopened.Store(ctx, "new.bin", bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Store with SHA-256: %v", err)
	}
	if oldCID.Algorithm() != cid.AlgBlake3 || newCID.Algorithm() != cid.AlgSHA256 {
		t.Fatalf("CID algorithms old=%v new=%v", oldCID.Algorithm(), newCID.Algorithm())
	}
}

func TestOpenRejectsWriteLimitsChunkingCannotRepresent(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	n, err := repository.Init(ctx, validInitConfig(dataDir))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	config := validConfig(dataDir)
	config.MaxChunks = 1
	config.MaxFileSize = 65
	_, err = repository.Open(ctx, config)
	if !errors.Is(err, repository.ErrInvalidConfig) {
		t.Fatalf("Open returned %v, want ErrInvalidConfig", err)
	}
	for _, value := range []string{"max_file_size=65", "max_chunks=1", "min_chunk_size=64"} {
		if !strings.Contains(err.Error(), value) {
			t.Fatalf("Open error %q does not contain %q", err, value)
		}
	}
}

func TestFailedInitDoesNotPersistChunking(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	invalid := validInitConfig(dataDir)
	invalid.MaxFileSize = int64(invalid.MaxChunks*invalid.Chunking.MinSize) + 1

	if _, err := repository.Init(ctx, invalid); !errors.Is(err, repository.ErrInvalidConfig) {
		t.Fatalf("Init returned %v, want ErrInvalidConfig", err)
	}

	retry := validInitConfig(dataDir)
	retry.Chunking.MinSize = 128
	retry.Chunking.NormalSize = 256
	retry.Chunking.MaxSize = 512
	n, err := repository.Init(ctx, retry)
	if err != nil {
		t.Fatalf("retry Init: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestRepository_StoreRetrieveDeleteGCAndScrub(t *testing.T) {
	n, err := repository.Init(context.Background(), validInitConfig(filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })
	ctx := context.Background()
	content := bytes.Repeat([]byte("strata"), 40)
	manifestCID, err := n.Store(ctx, "data.bin", bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	reader, manifest, err := n.Retrieve(ctx, manifestCID)
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	retrieved, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close reader: %v", err)
	}
	if !bytes.Equal(retrieved, content) || manifest.Size != int64(len(content)) {
		t.Fatalf("retrieved file mismatch: size=%d", manifest.Size)
	}
	issues, err := n.Scrub(ctx)
	if err != nil || len(issues) != 0 {
		t.Fatalf("healthy scrub returned issues=%+v err=%v", issues, err)
	}

	if err := n.Delete(ctx, manifestCID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, err := n.Retrieve(ctx, manifestCID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Retrieve after delete returned %v, want ErrNotFound", err)
	}
	dryReport, err := n.RunGC(ctx, true)
	if err != nil || dryReport.ChunksDeleted == 0 {
		t.Fatalf("dry-run did not find retained orphan chunks: report=%+v err=%v", dryReport, err)
	}
	report, err := n.RunGC(ctx, false)
	if err != nil || report.ChunksDeleted != dryReport.ChunksDeleted {
		t.Fatalf("GC report mismatch: dry=%+v actual=%+v err=%v", dryReport, report, err)
	}
}

func TestRepository_ReopenPreservesEmptyAndMultichunkFiles(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	n, err := repository.Init(ctx, validInitConfig(dataDir))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })
	files := []struct {
		name string
		data []byte
		cid  cid.CID
	}{
		{name: "empty.bin"},
		{name: "multichunk.bin", data: bytes.Repeat([]byte("strata"), 80)},
	}
	for index := range files {
		files[index].cid, err = n.Store(ctx, files[index].name, bytes.NewReader(files[index].data))
		if err != nil {
			t.Fatalf("Store %s: %v", files[index].name, err)
		}
	}
	baselineList, next, err := n.List(ctx, nil, len(files))
	if err != nil || next != nil || len(baselineList) != len(files) {
		t.Fatalf("initial List: count=%d next=%v err=%v", len(baselineList), next, err)
	}
	uniqueChunks := make(map[cid.CID]struct{})
	for _, stored := range baselineList {
		for _, reference := range stored.Manifest.Chunks {
			uniqueChunks[reference.CID] = struct{}{}
		}
	}
	baselineGC, err := n.RunGC(ctx, true)
	if err != nil {
		t.Fatalf("initial dry-run GC: %v", err)
	}
	if baselineGC.ManifestsScanned != len(files) || baselineGC.ChunksReferenced != len(uniqueChunks) || baselineGC.ChunksScanned != len(uniqueChunks) || baselineGC.ChunksDeleted != 0 {
		t.Fatalf("unexpected initial GC report: %+v", baselineGC)
	}
	phases := []struct {
		name   string
		reopen bool
	}{
		{name: "before reopen"},
		{name: "after reopen", reopen: true},
	}
	for _, phase := range phases {
		t.Run(phase.name, func(t *testing.T) {
			if phase.reopen {
				if err := n.Close(); err != nil {
					t.Fatalf("Close before reopen: %v", err)
				}
				reopened, err := repository.Open(ctx, validConfig(dataDir))
				if err != nil {
					t.Fatalf("Open persisted repository: %v", err)
				}
				n = reopened
			}
			for _, stored := range files {
				t.Run(stored.name, func(t *testing.T) {
					reader, manifest, err := n.Retrieve(ctx, stored.cid)
					if err != nil {
						t.Fatalf("Retrieve: %v", err)
					}
					got, readErr := io.ReadAll(reader)
					closeErr := reader.Close()
					if readErr != nil || closeErr != nil {
						t.Fatalf("read=%v close=%v", readErr, closeErr)
					}
					if !bytes.Equal(got, stored.data) || manifest.Name != stored.name || manifest.Size != int64(len(stored.data)) {
						t.Fatalf("retrieved file changed: data=%q manifest=%+v", got, manifest)
					}
					if len(stored.data) == 0 && len(manifest.Chunks) != 0 {
						t.Fatalf("empty file has %d references", len(manifest.Chunks))
					}
					if len(stored.data) > 0 && len(manifest.Chunks) < 2 {
						t.Fatalf("expected multichunk file, got %d references", len(manifest.Chunks))
					}
					var total uint64
					for _, reference := range manifest.Chunks {
						if reference.Size == 0 {
							t.Fatal("zero-sized reference")
						}
						total += reference.Size
					}
					if total != uint64(len(stored.data)) {
						t.Fatalf("reference sum is %d, want %d", total, len(stored.data))
					}
					storedAgain, err := n.Store(ctx, stored.name, bytes.NewReader(stored.data))
					if err != nil || storedAgain != stored.cid {
						t.Fatalf("Store changed CID: got=%s want=%s err=%v", storedAgain, stored.cid, err)
					}
				})
			}
			listed, next, err := n.List(ctx, nil, len(files))
			if err != nil || next != nil || !reflect.DeepEqual(listed, baselineList) {
				t.Fatalf("List changed ordered references: got=%+v want=%+v next=%v err=%v", listed, baselineList, next, err)
			}
			issues, err := n.Scrub(ctx)
			if err != nil || len(issues) != 0 {
				t.Fatalf("scrub: issues=%+v err=%v", issues, err)
			}
			for _, mode := range []struct {
				name   string
				dryRun bool
			}{{name: "dry run", dryRun: true}, {name: "real sweep"}} {
				t.Run(mode.name, func(t *testing.T) {
					report, err := n.RunGC(ctx, mode.dryRun)
					if err != nil || report != baselineGC {
						t.Fatalf("GC changed: got=%+v want=%+v err=%v", report, baselineGC, err)
					}
				})
			}
		})
	}
	for _, stored := range files {
		if err := n.Delete(ctx, stored.cid); err != nil {
			t.Fatalf("Delete %s after reopen: %v", stored.name, err)
		}
		reader, _, err := n.Retrieve(ctx, stored.cid)
		if reader != nil {
			_ = reader.Close()
		}
		if !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Retrieve deleted %s: got %v, want ErrNotFound", stored.name, err)
		}
	}
	listed, next, err := n.List(ctx, nil, len(files))
	if err != nil || next != nil || len(listed) != 0 {
		t.Fatalf("List after delete: count=%d next=%v err=%v", len(listed), next, err)
	}
	dryReport, err := n.RunGC(ctx, true)
	if err != nil || dryReport.ManifestsScanned != 0 || dryReport.ChunksReferenced != 0 || dryReport.ChunksScanned != len(uniqueChunks) || dryReport.ChunksDeleted != len(uniqueChunks) {
		t.Fatalf("GC after delete: report=%+v err=%v", dryReport, err)
	}
	report, err := n.RunGC(ctx, false)
	if err != nil || report != dryReport {
		t.Fatalf("GC sweep: dry=%+v actual=%+v err=%v", dryReport, report, err)
	}
	report, err = n.RunGC(ctx, false)
	if err != nil || report.ManifestsScanned != 0 || report.ChunksScanned != 0 || report.ChunksDeleted != 0 {
		t.Fatalf("GC did not remove all orphan chunks: report=%+v err=%v", report, err)
	}
	issues, err := n.Scrub(ctx)
	if err != nil || len(issues) != 0 {
		t.Fatalf("scrub after sweep: issues=%+v err=%v", issues, err)
	}
}

func TestRepository_ReclaimSpaceAfterGCPreservesReachableContent(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	config := validInitConfig(dataDir)
	config.MaxFileSize = 4 << 20
	config.MaxChunks = 256
	config.Chunking = chunker.Config{Algorithm: chunker.FastCDC, MinSize: 16 << 10, NormalSize: 64 << 10, MaxSize: 256 << 10}
	repo, err := repository.Init(ctx, config)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	contents := make([][]byte, 4)
	cids := make([]cid.CID, len(contents))
	for i := range contents {
		contents[i] = randomBytes(t, 1<<20)
		cids[i], err = repo.Store(ctx, fmt.Sprintf("file-%d.bin", i), bytes.NewReader(contents[i]))
		if err != nil {
			t.Fatalf("Store %d: %v", i, err)
		}
	}
	for _, removed := range cids[1:] {
		if err := repo.Delete(ctx, removed); err != nil {
			t.Fatalf("Delete: %v", err)
		}
	}
	report, err := repo.RunGC(ctx, false)
	if err != nil || report.ChunksDeleted == 0 {
		t.Fatalf("RunGC: report=%+v err=%v", report, err)
	}

	space, err := repo.ReclaimSpace(ctx)
	if err != nil {
		t.Fatalf("ReclaimSpace: %v", err)
	}
	if space.ReclaimedBytes() < 1<<20 {
		t.Fatalf("reclaimed %d bytes after removing 3 MiB of unique content: %+v", space.ReclaimedBytes(), space)
	}
	requireRetrieved(t, repo, cids[0], contents[0])
	extra := randomBytes(t, 64<<10)
	extraCID, err := repo.Store(ctx, "after-reclaim.bin", bytes.NewReader(extra))
	if err != nil {
		t.Fatalf("Store after reclaim: %v", err)
	}
	if err := repo.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := repository.Open(ctx, config.Config)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if issues, err := reopened.Scrub(ctx); err != nil || len(issues) != 0 {
		t.Fatalf("Scrub after reclaim: issues=%+v err=%v", issues, err)
	}
	requireRetrieved(t, reopened, cids[0], contents[0])
	requireRetrieved(t, reopened, extraCID, extra)
}

func randomBytes(t *testing.T, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}

func requireRetrieved(t *testing.T, repo *repository.Repository, manifestCID cid.CID, want []byte) {
	t.Helper()
	reader, _, err := repo.Retrieve(context.Background(), manifestCID)
	if err != nil {
		t.Fatalf("Retrieve %s: %v", manifestCID, err)
	}
	defer reader.Close()
	got, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("Retrieve %s: err=%v equal=%t", manifestCID, err, bytes.Equal(got, want))
	}
}

func TestRepository_GCWaitsForOpenRetrieval(t *testing.T) {
	n, err := repository.Init(context.Background(), validInitConfig(filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })
	manifestCID, err := n.Store(context.Background(), "data.bin", bytes.NewReader(bytes.Repeat([]byte("x"), 300)))
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	reader, _, err := n.Retrieve(context.Background(), manifestCID)
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := n.RunGC(context.Background(), false)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("GC completed while retrieval was open: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close reader: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("GC after reader close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("GC remained blocked after reader close")
	}
}

func TestRepository_RetrievalTerminalStatesReleaseResources(t *testing.T) {
	t.Run("EOF", func(t *testing.T) {
		n, err := repository.Init(context.Background(), validInitConfig(filepath.Join(t.TempDir(), "data")))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { _ = n.Close() })
		manifestCID, err := n.Store(context.Background(), "eof.bin", bytes.NewReader(bytes.Repeat([]byte("e"), 300)))
		if err != nil {
			t.Fatalf("Store: %v", err)
		}
		reader, _, err := n.Retrieve(context.Background(), manifestCID)
		if err != nil {
			t.Fatalf("Retrieve: %v", err)
		}
		t.Cleanup(func() { _ = reader.Close() })

		if _, err := io.ReadAll(reader); err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		gcDone := make(chan error, 1)
		go func() {
			_, err := n.RunGC(context.Background(), false)
			gcDone <- err
		}()
		select {
		case err := <-gcDone:
			if err != nil {
				t.Fatalf("GC after EOF: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("GC remained blocked after EOF")
		}
		if err := reader.Close(); err != nil {
			t.Fatalf("Repeated Close after EOF: %v", err)
		}
	})

	t.Run("context cancellation", func(t *testing.T) {
		n, err := repository.Init(context.Background(), validInitConfig(filepath.Join(t.TempDir(), "data")))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { _ = n.Close() })
		manifestCID, err := n.Store(context.Background(), "cancel.bin", bytes.NewReader(bytes.Repeat([]byte("c"), 300)))
		if err != nil {
			t.Fatalf("Store: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		reader, _, err := n.Retrieve(ctx, manifestCID)
		if err != nil {
			t.Fatalf("Retrieve: %v", err)
		}
		cancel()

		if _, err := io.ReadAll(reader); !errors.Is(err, context.Canceled) {
			t.Fatalf("ReadAll error = %v, want context.Canceled", err)
		}
		if _, err := n.RunGC(context.Background(), false); err != nil {
			t.Fatalf("GC after cancellation: %v", err)
		}
	})

	t.Run("terminal read error", func(t *testing.T) {
		dataDir := filepath.Join(t.TempDir(), "data")
		n, err := repository.Init(context.Background(), validInitConfig(dataDir))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		manifestCID, err := n.Store(context.Background(), "missing.bin", bytes.NewReader(bytes.Repeat([]byte("m"), 300)))
		if err != nil {
			t.Fatalf("Store: %v", err)
		}
		if err := n.Close(); err != nil {
			t.Fatalf("Close before corruption: %v", err)
		}

		db, err := storage.NewBadger(dataDir)
		if err != nil {
			t.Fatalf("Open Badger: %v", err)
		}
		ctx := context.Background()
		var after []byte
		for {
			keys, next, err := db.ListKeysPage(ctx, []byte("chunk:"), after, 100)
			if err != nil {
				t.Fatalf("List chunks: %v", err)
			}
			for _, key := range keys {
				if err := db.Delete(ctx, key); err != nil {
					t.Fatalf("Delete chunk: %v", err)
				}
			}
			if next == nil {
				break
			}
			after = next
		}
		if err := db.Close(); err != nil {
			t.Fatalf("Close Badger: %v", err)
		}

		n, err = repository.Open(ctx, validConfig(dataDir))
		if err != nil {
			t.Fatalf("Open repository: %v", err)
		}
		t.Cleanup(func() { _ = n.Close() })
		reader, _, err := n.Retrieve(ctx, manifestCID)
		if err != nil {
			t.Fatalf("Retrieve: %v", err)
		}
		if _, err := io.ReadAll(reader); err == nil {
			t.Fatal("ReadAll succeeded for missing chunk")
		}
		if _, err := n.RunGC(ctx, false); err != nil {
			t.Fatalf("GC after terminal read error: %v", err)
		}
	})
}

func TestRepository_GCConcurrentWithStoreRetrieveAndDelete(t *testing.T) {
	n, err := repository.Init(context.Background(), validInitConfig(filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })
	ctx := context.Background()
	deleteCID, err := n.Store(ctx, "delete.bin", bytes.NewReader(bytes.Repeat([]byte("d"), 300)))
	if err != nil {
		t.Fatalf("store delete target: %v", err)
	}
	retrieveCID, err := n.Store(ctx, "retrieve.bin", bytes.NewReader(bytes.Repeat([]byte("r"), 300)))
	if err != nil {
		t.Fatalf("store retrieve target: %v", err)
	}

	start := make(chan struct{})
	errorsFound := make(chan error, 4)
	var wait sync.WaitGroup
	wait.Add(4)
	go func() {
		defer wait.Done()
		<-start
		_, err := n.Store(ctx, "new.bin", bytes.NewReader(bytes.Repeat([]byte("n"), 300)))
		errorsFound <- err
	}()
	go func() {
		defer wait.Done()
		<-start
		reader, _, err := n.Retrieve(ctx, retrieveCID)
		if err == nil {
			_, err = io.ReadAll(reader)
			closeErr := reader.Close()
			if err == nil {
				err = closeErr
			}
		}
		errorsFound <- err
	}()
	go func() {
		defer wait.Done()
		<-start
		errorsFound <- n.Delete(ctx, deleteCID)
	}()
	go func() {
		defer wait.Done()
		<-start
		_, err := n.RunGC(ctx, false)
		errorsFound <- err
	}()
	close(start)
	wait.Wait()
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Fatalf("concurrent operation failed: %v", err)
		}
	}
	if _, err := n.RunGC(ctx, false); err != nil {
		t.Fatalf("final GC: %v", err)
	}
	issues, err := n.Scrub(ctx)
	if err != nil || len(issues) != 0 {
		t.Fatalf("post-concurrency scrub returned issues=%+v err=%v", issues, err)
	}
}

func TestRepository_StoreConcurrencyRespectsConfiguredLimit(t *testing.T) {
	config := validInitConfig(filepath.Join(t.TempDir(), "data"))
	config.Config.MaxConcurrentIngestions = 2
	n, err := repository.Init(context.Background(), config)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	releases := []chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	t.Cleanup(func() {
		for _, release := range releases {
			closeSignal(release)
		}
	})
	started := []chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	errs := make(chan error, 3)
	for i := range 3 {
		reader := &gatedReader{
			started: started[i],
			release: releases[i],
			data:    bytes.Repeat([]byte{byte('a' + i)}, 128),
		}
		go func(index int) {
			_, err := n.Store(context.Background(), fmt.Sprintf("file-%d.bin", index), reader)
			errs <- err
		}(i)
	}

	deadline := time.After(2 * time.Second)
	for startedCount(started) < 2 {
		select {
		case <-deadline:
			t.Fatalf("expected 2 started ingestions, got %d", startedCount(started))
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := startedCount(started); got != 2 {
		t.Fatalf("ingestion limit exceeded before release: started=%d want=2", got)
	}

	for _, release := range releases {
		closeSignal(release)
	}
	for range 3 {
		if err := <-errs; err != nil {
			t.Fatalf("Store failed: %v", err)
		}
	}
}

func TestRepository_StoreRejectsNilReader(t *testing.T) {
	n, err := repository.Init(context.Background(), validInitConfig(filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	_, err = n.Store(context.Background(), "nil.bin", nil)
	if !errors.Is(err, file.ErrNilReader) {
		t.Fatalf("Store nil reader error = %v, want file.ErrNilReader", err)
	}
}

func TestRepository_StoreWaitForSlotIsCancellable(t *testing.T) {
	config := validInitConfig(filepath.Join(t.TempDir(), "data"))
	config.Config.MaxConcurrentIngestions = 1
	n, err := repository.Init(context.Background(), config)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	release := make(chan struct{})
	t.Cleanup(func() { closeSignal(release) })
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := n.Store(context.Background(), "holding.bin", &gatedReader{
			started: started,
			release: release,
			data:    bytes.Repeat([]byte("h"), 128),
		})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first ingestion did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err = n.Store(ctx, "canceled.bin", bytes.NewReader([]byte("canceled")))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Store while waiting for slot error = %v, want context deadline exceeded", err)
	}

	closeSignal(release)
	if err := <-done; err != nil {
		t.Fatalf("holding Store failed: %v", err)
	}
}

func TestRepository_MaintenanceWaitForSlotIsCancellable(t *testing.T) {
	config := validInitConfig(filepath.Join(t.TempDir(), "data"))
	config.Config.MaxConcurrentMaintenance = 1
	n, err := repository.Init(context.Background(), config)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	manifestCID, err := n.Store(context.Background(), "hold.bin", bytes.NewReader(bytes.Repeat([]byte("h"), 300)))
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	reader, _, err := n.Retrieve(context.Background(), manifestCID)
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	t.Cleanup(func() {
		if reader != nil {
			_ = reader.Close()
		}
	})

	firstMaintenanceDone := make(chan error, 1)
	go func() {
		_, err := n.RunGC(context.Background(), true)
		firstMaintenanceDone <- err
	}()

	deadline := time.After(2 * time.Second)
	for {
		if n.InFlight().Maintenance == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("first maintenance did not acquire slot: %+v", n.InFlight())
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err = n.RunGC(ctx, true)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second maintenance error = %v, want context deadline exceeded", err)
	}

	if err := reader.Close(); err != nil {
		t.Fatalf("close retrieval reader: %v", err)
	}
	if err := <-firstMaintenanceDone; err != nil {
		t.Fatalf("first maintenance failed: %v", err)
	}
}

func TestRepository_MaintenanceNotStarvedByContinuousIngestion(t *testing.T) {
	config := validInitConfig(filepath.Join(t.TempDir(), "data"))
	config.Config.MaxConcurrentIngestions = 1
	config.Config.MaxConcurrentMaintenance = 1
	n, err := repository.Init(context.Background(), config)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	ingestCtx, cancelIngest := context.WithCancel(context.Background())
	t.Cleanup(cancelIngest)
	workerErrs := make(chan error, 3)
	var workers sync.WaitGroup
	for worker := 0; worker < 3; worker++ {
		workerID := worker
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := 0; ; i++ {
				select {
				case <-ingestCtx.Done():
					return
				default:
				}
				name := "continuous-" + strconv.Itoa(workerID) + "-" + strconv.Itoa(i) + ".bin"
				_, err := n.Store(ingestCtx, name, bytes.NewReader(bytes.Repeat([]byte("x"), 256)))
				if err != nil && !errors.Is(err, context.Canceled) {
					workerErrs <- err
					return
				}
			}
		}()
	}

	time.Sleep(100 * time.Millisecond)
	gcCtx, cancelGC := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelGC()
	if _, err := n.RunGC(gcCtx, true); err != nil {
		t.Fatalf("RunGC under continuous ingestion failed: %v", err)
	}
	cancelIngest()
	workers.Wait()
	close(workerErrs)
	for err := range workerErrs {
		t.Fatalf("continuous ingestion worker failed: %v", err)
	}
}

func TestRepository_InFlightCounters(t *testing.T) {
	config := validInitConfig(filepath.Join(t.TempDir(), "data"))
	config.Config.MaxConcurrentIngestions = 1
	n, err := repository.Init(context.Background(), config)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	reader, writer := io.Pipe()
	t.Cleanup(func() {
		_ = writer.Close()
		_ = reader.Close()
	})
	storeDone := make(chan error, 1)
	go func() {
		_, err := n.Store(context.Background(), "pipe.bin", reader)
		storeDone <- err
	}()

	payload := bytes.Repeat([]byte("x"), 128)
	if _, err := writer.Write(payload); err != nil {
		t.Fatalf("pipe write: %v", err)
	}

	deadline := time.After(2 * time.Second)
	for {
		counters := n.InFlight()
		if counters.Ingestions == 1 && counters.IngestionBytes >= int64(len(payload)) {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("unexpected counters while ingesting: %+v", counters)
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}

	maintenanceDone := make(chan error, 1)
	go func() {
		_, err := n.RunGC(context.Background(), true)
		maintenanceDone <- err
	}()

	deadline = time.After(2 * time.Second)
	for {
		if n.InFlight().Maintenance == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("maintenance counter did not increase: %+v", n.InFlight())
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatalf("pipe close: %v", err)
	}
	if err := <-storeDone; err != nil {
		t.Fatalf("Store failed: %v", err)
	}
	if err := <-maintenanceDone; err != nil {
		t.Fatalf("RunGC failed: %v", err)
	}
	if counters := n.InFlight(); counters != (repository.InFlightCounters{}) {
		t.Fatalf("counters after completion = %+v, want zero", counters)
	}
}

func TestRepositoryOpenSecondProcessFailsAsAlreadyInUse(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	first, err := repository.Init(context.Background(), validInitConfig(dataDir))
	if err != nil {
		t.Fatalf("first Init: %v", err)
	}
	t.Cleanup(func() { _ = first.Close() })

	cmd := exec.Command(os.Args[0], "-test.run=^TestRepositoryOpenHelperProcess$")
	cmd.Env = append(os.Environ(),
		"STRATA_TEST_OPEN_HELPER=1",
		"STRATA_TEST_OPEN_DIR="+dataDir,
	)
	output, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 42 {
		t.Fatalf("second process returned err=%v output=%q, want exit 42", err, output)
	}

	message := string(output)
	for _, detail := range []string{"repository is already in use", dataDir, "stop the other process and retry"} {
		if !strings.Contains(message, detail) {
			t.Fatalf("second-process error %q does not contain %q", message, detail)
		}
	}
	if !strings.Contains(message, "storage directory lock held") || !strings.Contains(message, "resource temporarily unavailable") {
		t.Fatalf("second-process error lost original directory-lock diagnostic: %q", message)
	}
}

func TestRepository_ShutdownIdleAndRepeatedClose(t *testing.T) {
	n, err := repository.Init(context.Background(), validInitConfig(filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := n.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown idle repository: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("repeated Close: %v", err)
	}
	if _, _, err := n.List(context.Background(), nil, 1); !errors.Is(err, repository.ErrClosed) {
		t.Fatalf("List after shutdown error = %v, want repository.ErrClosed", err)
	}
}

func TestRepository_ClosedRepositoryReturnsErrClosedForSlotLimitedOperations(t *testing.T) {
	n, err := repository.Init(context.Background(), validInitConfig(filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	operations := []struct {
		name string
		call func() error
	}{
		{
			name: "Store",
			call: func() error {
				_, err := n.Store(context.Background(), "closed.bin", bytes.NewReader([]byte("x")))
				return err
			},
		},
		{
			name: "RunGC",
			call: func() error {
				_, err := n.RunGC(context.Background(), true)
				return err
			},
		},
		{
			name: "Scrub",
			call: func() error {
				_, err := n.Scrub(context.Background())
				return err
			},
		},
		{
			name: "ScrubAllChunks",
			call: func() error {
				_, err := n.ScrubAllChunks(context.Background(), func(maintenance.ScrubIssue) error { return nil })
				return err
			},
		},
		{
			name: "ScrubManifest",
			call: func() error {
				_, err := n.ScrubManifest(context.Background(), cid.CID{})
				return err
			},
		},
		{
			name: "Inspect",
			call: func() error {
				_, err := n.Inspect(context.Background())
				return err
			},
		},
		{
			name: "Similarity",
			call: func() error {
				_, err := n.Similarity(context.Background(), "a", "b")
				return err
			},
		},
		{
			name: "Backup",
			call: func() error {
				return n.Backup(context.Background(), &bytes.Buffer{})
			},
		},
	}

	const attempts = 16
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			for i := 0; i < attempts; i++ {
				if err := operation.call(); !errors.Is(err, repository.ErrClosed) {
					t.Fatalf("attempt %d: error = %v, want repository.ErrClosed", i+1, err)
				}
			}
		})
	}
}

func TestRepository_ShutdownRejectsNewOperations(t *testing.T) {
	n, err := repository.Init(context.Background(), validInitConfig(filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	release := make(chan struct{})
	t.Cleanup(func() { closeSignal(release) })
	started := make(chan struct{})
	storeDone := make(chan error, 1)
	go func() {
		_, err := n.Store(context.Background(), "holding.bin", &gatedReader{
			started: started,
			release: release,
			data:    bytes.Repeat([]byte("h"), 128),
		})
		storeDone <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("holding ingestion did not start")
	}

	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		shutdownDone <- n.Shutdown(ctx)
	}()

	deadline := time.After(2 * time.Second)
	for {
		_, _, err := n.List(context.Background(), nil, 1)
		if errors.Is(err, repository.ErrShuttingDown) {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("operations were not rejected during shutdown: %v", err)
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}

	closeSignal(release)
	if err := <-storeDone; err != nil {
		t.Fatalf("holding Store failed: %v", err)
	}
	if err := <-shutdownDone; err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
}

func TestRepository_ShutdownTimeoutThenDrain(t *testing.T) {
	n, err := repository.Init(context.Background(), validInitConfig(filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	release := make(chan struct{})
	t.Cleanup(func() { closeSignal(release) })
	started := make(chan struct{})
	storeDone := make(chan error, 1)
	go func() {
		_, err := n.Store(context.Background(), "holding.bin", &gatedReader{
			started: started,
			release: release,
			data:    bytes.Repeat([]byte("h"), 128),
		})
		storeDone <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("holding ingestion did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err = n.Shutdown(ctx)
	if !errors.Is(err, repository.ErrShutdownTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown timeout error = %v, want ErrShutdownTimeout + DeadlineExceeded", err)
	}
	if _, _, err := n.List(context.Background(), nil, 1); !errors.Is(err, repository.ErrShuttingDown) {
		t.Fatalf("List during draining shutdown error = %v, want repository.ErrShuttingDown", err)
	}

	closeSignal(release)
	if err := <-storeDone; err != nil {
		t.Fatalf("holding Store failed: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("Close after timeout drain: %v", err)
	}
	if _, _, err := n.List(context.Background(), nil, 1); !errors.Is(err, repository.ErrClosed) {
		t.Fatalf("List after final close error = %v, want repository.ErrClosed", err)
	}
}

func TestRepositoryOpenHelperProcess(t *testing.T) {
	if os.Getenv("STRATA_TEST_OPEN_HELPER") != "1" {
		return
	}
	dataDir := os.Getenv("STRATA_TEST_OPEN_DIR")
	_, err := repository.Open(context.Background(), validConfig(dataDir))
	if err == nil {
		t.Fatal("second repository process unexpectedly opened")
	}
	_, _ = os.Stderr.WriteString(err.Error())
	os.Exit(42)
}

type gatedReader struct {
	startedOnce sync.Once
	started     chan struct{}
	release     chan struct{}
	data        []byte
}

func (r *gatedReader) Read(p []byte) (int, error) {
	r.startedOnce.Do(func() {
		close(r.started)
	})
	<-r.release
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, io.EOF
	}
	return n, nil
}

func startedCount(chans []chan struct{}) int {
	count := 0
	for _, ch := range chans {
		select {
		case <-ch:
			count++
		default:
		}
	}
	return count
}

func closeSignal(ch chan struct{}) {
	defer func() {
		_ = recover()
	}()
	close(ch)
}
