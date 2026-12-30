package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/dgraph-io/badger/v4"
)

const (
	// A value-log file is rewritten once at least half of it is garbage.
	valueLogDiscardRatio = 0.5
	flattenWorkers       = 4
)

// ReclaimReport describes allocated storage bytes around a reclamation run.
type ReclaimReport struct {
	PhysicalBytesBefore int64
	PhysicalBytesAfter  int64
}

// ReclaimedBytes reports the decrease in allocated bytes, or zero if usage grew.
func (r ReclaimReport) ReclaimedBytes() int64 {
	return max(0, r.PhysicalBytesBefore-r.PhysicalBytesAfter)
}

// ReclaimSpace returns disk space held by deleted keys to the filesystem. It
// changes how values are stored but never which keys or values exist.
//
// Deletions only free space once an LSM compaction sees their tombstones, and
// value-log GC never rewrites the active value-log file. Badger cannot flush
// its memtable while open, so this closes it (flushing to L0), reopens it once
// with CompactL0OnClose to push L0 into the lower levels, then reopens it again,
// which also starts a new active value-log file. It then flattens the LSM and
// rewrites value-log files that are mostly garbage.
//
// A failed level 0 compaction or a partly failed flatten does not stop the
// remaining steps; the report is filled and ErrReclaimIncomplete returned.
//
// Callers must exclude every other use of this Badger for the whole call. If a
// reopen fails, storage stays closed: later operations return ErrClosed and
// Close only releases the directory lock. Flattening cannot be interrupted;
// cancellation is checked before reopening, before flattening, and between
// value-log rewrites. Cancellation after reopening leaves storage open.
func (b *Badger) ReclaimSpace(ctx context.Context) (ReclaimReport, error) {
	if b.directory == "" {
		return ReclaimReport{}, fmt.Errorf("reclaim space: %w: in-memory storage", errors.ErrUnsupported)
	}
	if b.readOnly {
		return ReclaimReport{}, fmt.Errorf("reclaim space: %w: read-only storage", errors.ErrUnsupported)
	}
	if err := ctx.Err(); err != nil {
		return ReclaimReport{}, err
	}
	if err := b.health.writeFailure(); err != nil {
		return ReclaimReport{}, fmt.Errorf("reclaim space: %w", err)
	}
	compactionFailures := b.health.compactionFailureCount()
	before, _, err := b.Usage(ctx)
	if err != nil {
		return ReclaimReport{}, fmt.Errorf("measure storage before reclaiming space: %w", err)
	}
	report := ReclaimReport{PhysicalBytesBefore: before}

	if err := b.reopenCompacted(); err != nil {
		return report, fmt.Errorf("reclaim space: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return report, fmt.Errorf("reclaim space: %w", err)
	}
	if err := b.db.Flatten(flattenWorkers); err != nil {
		return report, fmt.Errorf("reclaim space: flatten LSM tree: %w", b.translateError(err))
	}
	if err := b.collectValueLog(ctx); err != nil {
		return report, fmt.Errorf("reclaim space: %w", err)
	}

	after, _, err := b.Usage(ctx)
	if err != nil {
		return report, fmt.Errorf("measure storage after reclaiming space: %w", err)
	}
	report.PhysicalBytesAfter = after
	if err := b.health.compactionFailuresSince(compactionFailures); err != nil {
		return report, fmt.Errorf("reclaim space: %w", err)
	}
	return report, nil
}

// reopenCompacted keeps the directory lock throughout. On failure b.db remains
// the original, already closed handle, which reports ErrDBClosed.
func (b *Badger) reopenCompacted() error {
	if err := errors.Join(b.closeDB(b.db), b.health.writeFailure()); err != nil {
		return fmt.Errorf("close storage: %w", err)
	}
	compactOptions := badgerOptions(b.directory, false)
	compactOptions.CompactL0OnClose = true
	compacting, err := b.openDB(compactOptions)
	if err != nil {
		return fmt.Errorf("reopen storage to compact level 0: %w", b.translateError(err))
	}
	if err := errors.Join(b.closeDB(compacting), b.health.writeFailure()); err != nil {
		return fmt.Errorf("compact level 0: %w", err)
	}
	db, err := b.openDB(badgerOptions(b.directory, false))
	if err != nil {
		return fmt.Errorf("reopen storage: %w", b.translateError(err))
	}
	b.db = db
	return nil
}

func (b *Badger) collectValueLog(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := b.db.RunValueLogGC(valueLogDiscardRatio)
		if failure := b.health.writeFailure(); failure != nil {
			return b.translateError(errors.Join(failure, err))
		}
		if errors.Is(err, badger.ErrNoRewrite) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("value log GC: %w", b.translateError(err))
		}
	}
}
