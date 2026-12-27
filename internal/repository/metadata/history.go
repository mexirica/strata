package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mexirica/strata/internal/storage"
)

const CurrentMaintenanceHistoryVersion uint16 = 1

// MaintenanceRun describes the latest completed attempt, not an in-flight run.
type MaintenanceRun struct {
	Version     uint16    `json:"version"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Outcome     string    `json:"outcome"`
}

type MaintenanceHistory struct {
	GC     *MaintenanceRun `json:"gc"`
	Scrub  *MaintenanceRun `json:"scrub"`
	Backup *MaintenanceRun `json:"backup"`
}

func historyKey(operation string) ([]byte, error) {
	switch operation {
	case "gc", "scrub", "backup":
		return []byte("repository:maintenance:" + operation), nil
	default:
		return nil, fmt.Errorf("unknown maintenance operation %q", operation)
	}
}

func validateRun(run MaintenanceRun) error {
	if run.Version != CurrentMaintenanceHistoryVersion || run.StartedAt.IsZero() || run.CompletedAt.IsZero() || run.CompletedAt.Before(run.StartedAt) {
		return fmt.Errorf("%w: invalid maintenance history version or timestamps", ErrCorruptedRepositoryMetadata)
	}
	switch run.Outcome {
	case "success", "failure", "findings":
		return nil
	default:
		return fmt.Errorf("%w: invalid maintenance outcome %q", ErrCorruptedRepositoryMetadata, run.Outcome)
	}
}

func (s *Store) RecordMaintenance(ctx context.Context, operation string, run MaintenanceRun) error {
	key, err := historyKey(operation)
	if err != nil {
		return err
	}
	run.StartedAt = run.StartedAt.UTC()
	run.CompletedAt = run.CompletedAt.UTC()
	if err := validateRun(run); err != nil {
		return err
	}
	data, err := json.Marshal(run)
	if err != nil {
		return fmt.Errorf("encode maintenance history: %w", err)
	}
	if err := s.storage.Put(ctx, key, data); err != nil {
		return fmt.Errorf("record %s history: %w", operation, err)
	}
	return nil
}

func (s *Store) MaintenanceHistory(ctx context.Context) (MaintenanceHistory, error) {
	var history MaintenanceHistory
	for _, entry := range []struct {
		operation string
		target    **MaintenanceRun
	}{{"gc", &history.GC}, {"scrub", &history.Scrub}, {"backup", &history.Backup}} {
		key, err := historyKey(entry.operation)
		if err != nil {
			return MaintenanceHistory{}, err
		}
		data, err := s.storage.Get(ctx, key)
		if errors.Is(err, storage.ErrNotFound) {
			continue
		}
		if err != nil {
			return MaintenanceHistory{}, fmt.Errorf("read %s history: %w", entry.operation, err)
		}
		var run MaintenanceRun
		if err := json.Unmarshal(data, &run); err != nil {
			return MaintenanceHistory{}, fmt.Errorf("%w: decode %s history: %v", ErrCorruptedRepositoryMetadata, entry.operation, err)
		}
		if err := validateRun(run); err != nil {
			return MaintenanceHistory{}, fmt.Errorf("read %s history: %w", entry.operation, err)
		}
		*entry.target = &run
	}
	return history, nil
}
