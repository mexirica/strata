package repository

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/file"
	"github.com/mexirica/strata/internal/maintenance"
	"github.com/mexirica/strata/internal/progress"
	"github.com/mexirica/strata/internal/storage"
)

const (
	scrubName  = "scrub"
	backupName = "backup"
)

func makeSlotPool(limit int) chan struct{} {
	slots := make(chan struct{}, limit)
	for i := 0; i < limit; i++ {
		slots <- struct{}{}
	}
	return slots
}

func acquireSlot(ctx context.Context, slots chan struct{}, shutdown <-chan struct{}, shutdownErr func() error) error {
	if ctx == nil {
		return errors.New("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-shutdown:
		if shutdownErr != nil {
			return shutdownErr()
		}
		return ErrShuttingDown
	case <-slots:
		return nil
	}
}

func releaseSlot(slots chan struct{}) {
	slots <- struct{}{}
}

func (r *Repository) Store(ctx context.Context, name string, reader io.Reader) (cid.CID, error) {
	return r.StoreWithProgress(ctx, name, reader, nil)
}

// StoreWithProgress stores a file and reports progress without changing the
// publication or chunk-buffer ownership contract of Store. Reporter callbacks
// run synchronously while the shared repository lock is held; they must not
// call Repository operations.
func (r *Repository) StoreWithProgress(ctx context.Context, name string, reader io.Reader, reporter progress.Reporter) (cid.CID, error) {
	if reader == nil {
		return cid.CID{}, file.ErrNilReader
	}
	if err := acquireSlot(ctx, r.ingestionSlots, r.lifecycle.shutdownSignal, r.shutdownAdmissionError); err != nil {
		return cid.CID{}, err
	}
	defer releaseSlot(r.ingestionSlots)
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return cid.CID{}, err
	}
	defer endOperation()
	r.beginIngestion()
	var readBytes int64
	defer func() {
		r.endIngestion(readBytes)
	}()

	r.mu.RLock()
	defer r.mu.RUnlock()
	countedReader := &countingReader{
		reader: reader,
		onRead: func(n int) {
			readBytes += int64(n)
			r.addIngestionBytes(n)
		},
	}
	return r.files.StoreWithProgress(ctx, name, countedReader, reporter)
}

// Retrieve holds a shared repository lock until EOF, a terminal read error,
// or Close. Callers may stop early only by calling Close.
func (r *Repository) Retrieve(ctx context.Context, manifestCID cid.CID) (io.ReadCloser, *file.FileManifest, error) {
	return r.RetrieveWithProgress(ctx, manifestCID, nil)
}

// RetrieveWithProgress reports verified bytes streamed to the returned reader.
// Its initial callback runs on the caller; subsequent callbacks run on the
// producer goroutine while the shared repository lock remains held until the
// reader is closed. Callbacks must not call Repository operations or Close the
// retrieval reader, which waits for that producer to finish.
func (r *Repository) RetrieveWithProgress(ctx context.Context, manifestCID cid.CID, reporter progress.Reporter) (io.ReadCloser, *file.FileManifest, error) {
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	r.mu.RLock()
	reader, manifest, err := r.files.RetrieveWithProgress(ctx, manifestCID, reporter)
	if err != nil {
		r.mu.RUnlock()
		endOperation()
		return nil, nil, err
	}
	return &lockedReader{ReadCloser: reader, unlock: r.mu.RUnlock, done: endOperation}, manifest, nil
}

func (r *Repository) Delete(ctx context.Context, manifestCID cid.CID) error {
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return err
	}
	defer endOperation()
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.files.Delete(ctx, manifestCID)
}

func (r *Repository) List(ctx context.Context, after *cid.CID, limit int) ([]file.StoredManifest, *cid.CID, error) {
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer endOperation()
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.files.List(ctx, after, limit)
}

func (r *Repository) RunGC(ctx context.Context, dryRun bool) (maintenance.GCReport, error) {
	return r.RunGCWithProgress(ctx, dryRun, nil)
}

// RunGCWithProgress reports marking and sweep work while preserving dry-run
// semantics. Reporter callbacks run synchronously under the exclusive
// repository lock and must not call Repository operations.
func (r *Repository) RunGCWithProgress(ctx context.Context, dryRun bool, reporter progress.Reporter) (maintenance.GCReport, error) {
	if err := acquireSlot(ctx, r.maintenanceSlots, r.lifecycle.shutdownSignal, r.shutdownAdmissionError); err != nil {
		return maintenance.GCReport{}, err
	}
	defer releaseSlot(r.maintenanceSlots)
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return maintenance.GCReport{}, err
	}
	defer endOperation()
	r.beginMaintenance()
	defer r.endMaintenance()
	r.mu.Lock()
	defer r.mu.Unlock()
	started := time.Now()
	report, err := r.gc.RunWithProgress(ctx, dryRun, reporter)
	if !dryRun {
		err = r.recordMaintenance(ctx, "gc", started, false, err)
	}
	return report, err
}

// ReclaimSpace returns disk space freed by deletions, including chunks swept by
// garbage collection, to the filesystem under the exclusive repository lock.
// It does not change reachability or stored content. A reopen failure leaves
// the repository's storage closed; later operations fail until it is reopened.
func (r *Repository) ReclaimSpace(ctx context.Context) (storage.ReclaimReport, error) {
	if err := acquireSlot(ctx, r.maintenanceSlots, r.lifecycle.shutdownSignal, r.shutdownAdmissionError); err != nil {
		return storage.ReclaimReport{}, err
	}
	defer releaseSlot(r.maintenanceSlots)
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return storage.ReclaimReport{}, err
	}
	defer endOperation()
	r.beginMaintenance()
	defer r.endMaintenance()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.storage.ReclaimSpace(ctx)
}

func (r *Repository) Scrub(ctx context.Context) ([]maintenance.ScrubIssue, error) {
	return r.ScrubWithProgress(ctx, nil)
}

// ScrubWithProgress reports manifests and referenced chunks as they are checked.
// Reporter callbacks run synchronously under the exclusive repository lock and
// must not call Repository operations.
func (r *Repository) ScrubWithProgress(ctx context.Context, reporter progress.Reporter) ([]maintenance.ScrubIssue, error) {
	if err := acquireSlot(ctx, r.maintenanceSlots, r.lifecycle.shutdownSignal, r.shutdownAdmissionError); err != nil {
		return nil, err
	}
	defer releaseSlot(r.maintenanceSlots)
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer endOperation()
	r.beginMaintenance()
	defer r.endMaintenance()
	r.mu.Lock()
	defer r.mu.Unlock()
	started := time.Now()
	issues, err := r.scrubber.RunWithProgress(ctx, reporter)
	return issues, r.recordMaintenance(ctx, scrubName, started, len(issues) != 0, err)
}

// ScrubAllChunks streams findings under the exclusive scrub lock. The callback
// runs while the lock is held and must not call repository operations.
func (r *Repository) ScrubAllChunks(ctx context.Context, emit func(maintenance.ScrubIssue) error) (maintenance.ScrubReport, error) {
	return r.ScrubAllChunksWithProgress(ctx, emit, nil)
}

// ScrubAllChunksWithProgress reports manifest and physical-chunk verification.
// Both callbacks run synchronously under the exclusive repository lock and
// must not call Repository operations.
func (r *Repository) ScrubAllChunksWithProgress(ctx context.Context, emit func(maintenance.ScrubIssue) error, reporter progress.Reporter) (maintenance.ScrubReport, error) {
	if err := acquireSlot(ctx, r.maintenanceSlots, r.lifecycle.shutdownSignal, r.shutdownAdmissionError); err != nil {
		return maintenance.ScrubReport{}, err
	}
	defer releaseSlot(r.maintenanceSlots)
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return maintenance.ScrubReport{}, err
	}
	defer endOperation()
	r.beginMaintenance()
	defer r.endMaintenance()
	r.mu.Lock()
	defer r.mu.Unlock()
	started := time.Now()
	report, err := r.scrubber.RunAllChunksWithProgress(ctx, emit, reporter)
	return report, r.recordMaintenance(ctx, scrubName, started, report.Issues != 0, err)
}

// ScrubManifest checks one manifest and its referenced chunks under the same
// exclusive lock as Scrub.
func (r *Repository) ScrubManifest(ctx context.Context, manifestCID cid.CID) ([]maintenance.ScrubIssue, error) {
	return r.ScrubManifestWithProgress(ctx, manifestCID, nil)
}

// ScrubManifestWithProgress reports checks performed for one manifest.
// Reporter callbacks run synchronously under the exclusive repository lock and
// must not call Repository operations.
func (r *Repository) ScrubManifestWithProgress(ctx context.Context, manifestCID cid.CID, reporter progress.Reporter) ([]maintenance.ScrubIssue, error) {
	if err := acquireSlot(ctx, r.maintenanceSlots, r.lifecycle.shutdownSignal, r.shutdownAdmissionError); err != nil {
		return nil, err
	}
	defer releaseSlot(r.maintenanceSlots)
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer endOperation()
	r.beginMaintenance()
	defer r.endMaintenance()
	r.mu.Lock()
	defer r.mu.Unlock()
	started := time.Now()
	issues, err := r.scrubber.RunManifestWithProgress(ctx, manifestCID, reporter)
	return issues, r.recordMaintenance(ctx, scrubName, started, len(issues) != 0, err)
}

// Inspect holds an exclusive lock to report on a stable manifest and chunk set.
func (r *Repository) Inspect(ctx context.Context) (maintenance.InspectionReport, error) {
	if err := acquireSlot(ctx, r.maintenanceSlots, r.lifecycle.shutdownSignal, r.shutdownAdmissionError); err != nil {
		return maintenance.InspectionReport{}, err
	}
	defer releaseSlot(r.maintenanceSlots)
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return maintenance.InspectionReport{}, err
	}
	defer endOperation()
	r.beginMaintenance()
	defer r.endMaintenance()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inspector.Inspect(ctx)
}

// Similarity holds an exclusive lock for consistent name resolution and comparison.
func (r *Repository) Similarity(ctx context.Context, a, b string) (maintenance.SimilarityReport, error) {
	if err := acquireSlot(ctx, r.maintenanceSlots, r.lifecycle.shutdownSignal, r.shutdownAdmissionError); err != nil {
		return maintenance.SimilarityReport{}, err
	}
	defer releaseSlot(r.maintenanceSlots)
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return maintenance.SimilarityReport{}, err
	}
	defer endOperation()
	r.beginMaintenance()
	defer r.endMaintenance()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inspector.Similarity(ctx, a, b)
}

// Backup uses an exclusive lock to provide one repository-wide temporal
// snapshot across manifests, chunks, and metadata during stream export.
func (r *Repository) Backup(ctx context.Context, writer io.Writer) error {
	return r.BackupWithProgress(ctx, writer, nil)
}

// BackupWithProgress reports bytes written to the backup stream. Reporter
// callbacks run synchronously under the exclusive repository lock and must not
// call Repository operations.
func (r *Repository) BackupWithProgress(ctx context.Context, writer io.Writer, reporter progress.Reporter) error {
	if err := acquireSlot(ctx, r.maintenanceSlots, r.lifecycle.shutdownSignal, r.shutdownAdmissionError); err != nil {
		return err
	}
	defer releaseSlot(r.maintenanceSlots)
	endOperation, err := r.beginOperation(ctx)
	if err != nil {
		return err
	}
	defer endOperation()
	r.beginMaintenance()
	defer r.endMaintenance()
	r.mu.Lock()
	defer r.mu.Unlock()
	started := time.Now()
	if reporter != nil {
		if err := reporter(progress.Event{Operation: backupName, Phase: "stream"}); err != nil {
			return r.recordMaintenance(ctx, backupName, started, false, err)
		}
		writer = &progressCountingWriter{writer: writer, reporter: reporter}
	}
	err = r.storage.Backup(ctx, writer)
	return r.recordMaintenance(ctx, backupName, started, false, err)
}

type progressCountingWriter struct {
	writer   io.Writer
	reporter progress.Reporter
	bytes    int64
}

func (w *progressCountingWriter) Write(data []byte) (int, error) {
	n, err := w.writer.Write(data)
	w.bytes += int64(n)
	if n > 0 {
		if reportErr := w.reporter(progress.Event{
			Operation: backupName, Phase: "stream", BytesProcessed: w.bytes,
		}); reportErr != nil {
			return n, errors.Join(err, reportErr)
		}
	}
	return n, err
}
