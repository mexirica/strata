package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mexirica/strata/internal/repository/metadata"
)

// EffectiveConfig combines invocation preferences and persisted chunking policy.
type EffectiveConfig struct {
	DataDir                  string            `json:"data_dir"`
	HashAlgorithm            string            `json:"hash_algorithm"`
	Chunking                 metadata.Chunking `json:"chunking"`
	MaxFileSize              int64             `json:"max_file_size"`
	MaxChunks                int               `json:"max_chunks"`
	MaxNameBytes             int               `json:"max_name_bytes"`
	MaxConcurrentIngestions  int               `json:"max_concurrent_ingestions"`
	MaxConcurrentMaintenance int               `json:"max_concurrent_maintenance"`
}

// InfoReport separates logical content, unique chunk payloads, and disk allocation.
type InfoReport struct {
	FormatVersion         uint16                      `json:"format_version"`
	ManifestFormatVersion uint16                      `json:"manifest_format_version"`
	CreatedAt             time.Time                   `json:"created_at"`
	Config                EffectiveConfig             `json:"config"`
	ManifestCount         int64                       `json:"manifest_count"`
	ChunkCount            int64                       `json:"chunk_count"`
	LogicalBytes          int64                       `json:"logical_bytes"`
	UniqueBytes           int64                       `json:"unique_bytes"`
	PhysicalBytes         int64                       `json:"physical_bytes"`
	AvailableBytes        int64                       `json:"available_bytes"`
	DeduplicationRatio    *float64                    `json:"deduplication_ratio"`
	Maintenance           metadata.MaintenanceHistory `json:"maintenance"`
}

// Info verifies and counts content under an exclusive lock without modifying
// repository data. Heap usage is bounded by pages and individual objects; the
// existing inspector keeps its repository-wide index in temporary disk storage.
func (r *Repository) Info(ctx context.Context) (InfoReport, error) {
	if err := acquireSlot(ctx, r.maintenanceSlots, r.lifecycle.shutdownSignal, r.shutdownAdmissionError); err != nil {
		return InfoReport{}, err
	}
	defer releaseSlot(r.maintenanceSlots)
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return InfoReport{}, err
	}
	defer endOperation()
	r.beginMaintenance()
	defer r.endMaintenance()
	r.mu.Lock()
	defer r.mu.Unlock()

	summary, err := r.inspector.Summary(ctx)
	if err != nil {
		return InfoReport{}, fmt.Errorf("count repository content: %w", err)
	}
	physical, available, err := r.storage.Usage(ctx)
	if err != nil {
		return InfoReport{}, fmt.Errorf("measure repository space: %w", err)
	}
	store, err := metadata.NewStore(r.storage)
	if err != nil {
		return InfoReport{}, err
	}
	history, err := store.MaintenanceHistory(ctx)
	if err != nil {
		return InfoReport{}, err
	}
	cfg := r.config
	return InfoReport{
		FormatVersion:         r.metadata.FormatVersion,
		ManifestFormatVersion: r.metadata.ManifestFormatVersion,
		CreatedAt:             r.metadata.CreatedAt,
		Config: EffectiveConfig{
			DataDir:                  cfg.DataDir,
			HashAlgorithm:            cfg.HashAlgorithm.String(),
			Chunking:                 r.metadata.Chunking,
			MaxFileSize:              cfg.MaxFileSize,
			MaxChunks:                cfg.MaxChunks,
			MaxNameBytes:             cfg.MaxNameBytes,
			MaxConcurrentIngestions:  cfg.MaxConcurrentIngestions,
			MaxConcurrentMaintenance: cfg.MaxConcurrentMaintenance,
		},
		ManifestCount:      summary.TotalObjects,
		ChunkCount:         summary.UniqueChunks,
		LogicalBytes:       summary.LogicalBytes,
		UniqueBytes:        summary.PhysicalBytes,
		PhysicalBytes:      physical,
		AvailableBytes:     available,
		DeduplicationRatio: summary.DeduplicationRatio,
		Maintenance:        history,
	}, nil
}

// recordMaintenance runs under the operation's exclusive lock. Cancellation
// still records a failed attempt, with a bounded cleanup context. Recording
// errors are returned alongside the operation error; committed work is not undone.
func (r *Repository) recordMaintenance(ctx context.Context, operation string, started time.Time, findings bool, operationErr error) error {
	if r.readOnly {
		return operationErr
	}
	outcome := "success"
	if operationErr != nil {
		outcome = "failure"
	} else if findings {
		outcome = "findings"
	}
	run := metadata.MaintenanceRun{
		Version:     metadata.CurrentMaintenanceHistoryVersion,
		StartedAt:   started.UTC(),
		CompletedAt: started.Add(time.Since(started)).UTC(),
		Outcome:     outcome,
	}
	store, err := metadata.NewStore(r.storage)
	if err != nil {
		return errors.Join(operationErr, err)
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return errors.Join(operationErr, store.RecordMaintenance(recordCtx, operation, run))
}
