package repository_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/mexirica/strata/internal/progress"
	"github.com/mexirica/strata/internal/repository"
	"github.com/mexirica/strata/internal/repository/metadata"
	"github.com/mexirica/strata/internal/storage"
)

func TestInfo_ContentAndHistory(t *testing.T) {
	ctx := context.Background()
	cfg := validInitConfig(filepath.Join(t.TempDir(), "data"))
	repo, err := repository.Init(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	empty, err := repo.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if empty.ManifestCount != 0 || empty.ChunkCount != 0 || empty.LogicalBytes != 0 || empty.UniqueBytes != 0 || empty.DeduplicationRatio != nil {
		t.Fatalf("empty statistics: %+v", empty)
	}
	if empty.Maintenance.GC != nil || empty.Maintenance.Scrub != nil || empty.Maintenance.Backup != nil {
		t.Fatalf("unexpected history: %+v", empty.Maintenance)
	}
	if empty.FormatVersion != 1 || empty.ManifestFormatVersion != 1 || empty.CreatedAt.IsZero() || empty.Config.Chunking.MinSize != 64 || empty.Config.HashAlgorithm != "blake3" {
		t.Fatalf("metadata/config: %+v", empty)
	}
	if empty.PhysicalBytes <= 0 || empty.AvailableBytes <= 0 {
		t.Fatalf("filesystem sizes: %+v", empty)
	}

	content := bytes.Repeat([]byte{'x'}, 512)
	for _, name := range []string{"first", "second"} {
		if _, err := repo.Store(ctx, name, bytes.NewReader(content)); err != nil {
			t.Fatal(err)
		}
	}
	// All maximum-sized chunks have the same content, within and across files.
	shared, err := repo.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if shared.ManifestCount != 2 || shared.ChunkCount != 1 || shared.LogicalBytes != 1024 || shared.UniqueBytes != 256 || shared.DeduplicationRatio == nil || *shared.DeduplicationRatio != 4 {
		t.Fatalf("deduplicated statistics: %+v", shared)
	}
	orphan, err := repo.Store(ctx, "orphan", bytes.NewReader([]byte("orphan bytes")))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, orphan); err != nil {
		t.Fatal(err)
	}
	beforeGC, err := repo.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if beforeGC.ChunkCount != 2 || beforeGC.UniqueBytes != 268 || beforeGC.LogicalBytes != 1024 {
		t.Fatalf("orphan not counted: %+v", beforeGC)
	}
	if _, err := repo.RunGC(ctx, true); err != nil {
		t.Fatal(err)
	}
	dryRun, err := repo.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dryRun.Maintenance.GC != nil || dryRun.ChunkCount != beforeGC.ChunkCount {
		t.Fatalf("dry run changed content/history: %+v", dryRun)
	}
	if _, err := repo.RunGC(ctx, false); err != nil {
		t.Fatal(err)
	}
	if issues, err := repo.Scrub(ctx); err != nil || len(issues) != 0 {
		t.Fatalf("scrub: %v, %v", issues, err)
	}
	var backupEvents []progress.Event
	if err := repo.BackupWithProgress(ctx, io.Discard, func(event progress.Event) error {
		backupEvents = append(backupEvents, event)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(backupEvents) < 2 || backupEvents[len(backupEvents)-1].Operation != "backup" ||
		backupEvents[len(backupEvents)-1].BytesProcessed == 0 {
		t.Fatalf("backup progress events: %+v", backupEvents)
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := repository.OpenReadOnly(ctx, cfg.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	final, err := reopened.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if final.ChunkCount != 1 || final.UniqueBytes != 256 || final.CreatedAt != empty.CreatedAt {
		t.Fatalf("reopened info: %+v", final)
	}
	for _, run := range []*metadata.MaintenanceRun{final.Maintenance.GC, final.Maintenance.Scrub, final.Maintenance.Backup} {
		if run == nil || run.Outcome != "success" || run.CompletedAt.Before(run.StartedAt) {
			t.Fatalf("invalid maintenance run: %+v", final.Maintenance)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := reopened.Info(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled info: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Info(ctx); !errors.Is(err, repository.ErrClosed) {
		t.Fatalf("closed info: %v", err)
	}
}

func TestInfo_PaginatesManifests(t *testing.T) {
	ctx := context.Background()
	repo, err := repository.Init(ctx, validInitConfig(filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	for index := range 1001 {
		// Distinct names publish distinct empty manifests without chunk writes.
		name := "file-" + strconv.Itoa(index)
		if _, err := repo.Store(ctx, name, bytes.NewReader(nil)); err != nil {
			t.Fatal(err)
		}
	}
	report, err := repo.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.ManifestCount != 1001 || report.ChunkCount != 0 || report.DeduplicationRatio != nil {
		t.Fatalf("paginated info: %+v", report)
	}
}

type canceledBackupWriter struct{ cancel context.CancelFunc }

func (w canceledBackupWriter) Write([]byte) (int, error) {
	w.cancel()
	return 0, context.Canceled
}

func TestInfo_RecordsCanceledBackup(t *testing.T) {
	ctx := context.Background()
	cfg := validInitConfig(filepath.Join(t.TempDir(), "data"))
	repo, err := repository.Init(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := repo.Backup(canceled, canceledBackupWriter{cancel}); !errors.Is(err, context.Canceled) {
		t.Fatalf("backup cancellation not propagated: %v", err)
	}
	report, err := repo.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.Maintenance.Backup == nil || report.Maintenance.Backup.Outcome != "failure" {
		t.Fatalf("canceled backup not recorded: %+v", report.Maintenance)
	}
}

func TestInfo_RecordsScrubFindings(t *testing.T) {
	ctx := context.Background()
	cfg := validInitConfig(filepath.Join(t.TempDir(), "data"))
	repo, err := repository.Init(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	id, err := repo.Store(ctx, "missing-chunk", bytes.NewReader([]byte("data")))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := storage.NewBadger(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keys, _, err := db.ListKeysPage(ctx, []byte("chunk:"), nil, 10)
	if err != nil || len(keys) != 1 {
		t.Fatalf("fixture chunk keys: %v, %v", keys, err)
	}
	if err := db.Delete(ctx, keys[0]); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	repo, err = repository.Open(ctx, cfg.Config)
	if err != nil {
		t.Fatal(err)
	}
	issues, err := repo.ScrubManifest(ctx, id)
	if err != nil || len(issues) == 0 {
		t.Fatalf("scrub findings: %v, %v", issues, err)
	}
	if _, err := repo.Info(ctx); err == nil {
		t.Fatal("info hid missing referenced chunk")
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = storage.NewReadOnlyBadger(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := metadata.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	history, err := store.MaintenanceHistory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if history.Scrub == nil || history.Scrub.Outcome != "findings" {
		t.Fatalf("scrub outcome: %+v", history)
	}
}
