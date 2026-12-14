// Package repository opens and composes a Strata repository.
package repository

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/mexirica/strata/internal/buildinfo"
	"github.com/mexirica/strata/internal/content/cas"
	"github.com/mexirica/strata/internal/content/chunker"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/content/hasher"
	"github.com/mexirica/strata/internal/file"
	"github.com/mexirica/strata/internal/maintenance"
	"github.com/mexirica/strata/internal/repository/metadata"
	"github.com/mexirica/strata/internal/storage"
)

const (
	maintenancePageSize     = 1000
	manifestFixedSize       = 34
	manifestReferenceSize   = 42
	manifestOverflowReserve = manifestFixedSize
	defaultIngestionLimit   = 4
	defaultMaintenanceLimit = 1
)

var (
	ErrInvalidConfig = errors.New("invalid repository config")
	ErrAlreadyInUse  = errors.New("repository is already in use")
)

// RestoreIntegrityError reports integrity failures found by the post-restore scrub.
type RestoreIntegrityError struct {
	Issues []maintenance.ScrubIssue
}

func (e *RestoreIntegrityError) Error() string {
	if e == nil || len(e.Issues) == 0 {
		return "restored repository integrity check found issues"
	}
	return fmt.Sprintf("restored repository integrity check found %d issue(s): %s", len(e.Issues), e.Issues[0].String())
}

func (e *RestoreIntegrityError) Unwrap() error {
	if e == nil || len(e.Issues) == 0 {
		return nil
	}
	return e.Issues[0].Err
}

type Config struct {
	DataDir                  string
	HashAlgorithm            cid.Algorithm
	MaxFileSize              int64
	MaxChunks                int
	MaxNameBytes             int
	MaxConcurrentIngestions  int
	MaxConcurrentMaintenance int
}

type InitConfig struct {
	Config
	Chunking chunker.Config
}

type Repository struct {
	mu               sync.RWMutex
	storage          *storage.Badger
	files            *file.FileService
	gc               *maintenance.GarbageCollector
	scrubber         *maintenance.Scrubber
	inspector        *maintenance.Inspector
	ingestionSlots   chan struct{}
	maintenanceSlots chan struct{}
	statsMu          sync.Mutex
	stats            InFlightCounters
	closeOnce        sync.Once
	closeErr         error
}

// InFlightCounters reports current repository operation gauges for observability.
type InFlightCounters struct {
	Ingestions     int
	Maintenance    int
	IngestionBytes int64
}

// Init creates metadata only in an empty repository, or checks compatibility
// with existing metadata. Persisted chunking is immutable across repeated init.
func Init(ctx context.Context, config InitConfig) (*Repository, error) {
	config.Config = applyDefaults(config.Config)
	if err := validateConfig(config.Config); err != nil {
		return nil, err
	}
	if _, err := chunker.NewCDC(config.Chunking); err != nil {
		return nil, fmt.Errorf("%w: chunking: %v", ErrInvalidConfig, err)
	}
	repoMetadata := metadata.NewMetadata(time.Now(), buildinfo.Version, metadata.Chunking{
		Algorithm:  config.Chunking.Algorithm,
		MinSize:    config.Chunking.MinSize,
		NormalSize: config.Chunking.NormalSize,
		MaxSize:    config.Chunking.MaxSize,
	})
	return open(ctx, config.Config, &repoMetadata)
}

// Open requires existing metadata and uses its chunking policy, not process
// defaults. The returned Repository owns storage and must be closed by the caller.
func Open(ctx context.Context, config Config) (*Repository, error) {
	config = applyDefaults(config)
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	return open(ctx, config, nil)
}

func open(ctx context.Context, config Config, candidate *metadata.Metadata) (*Repository, error) {
	contentHasher, err := hasher.ForAlgorithm(config.HashAlgorithm)
	if err != nil {
		return nil, fmt.Errorf("create hasher: %w", err)
	}

	db, err := storage.NewBadger(config.DataDir)
	if err != nil {
		if errors.Is(err, storage.ErrAlreadyInUse) {
			return nil, fmt.Errorf("%w: repository data directory %q is already in use; stop the other process and retry: %w",
				ErrAlreadyInUse, config.DataDir, err)
		}
		return nil, fmt.Errorf("open storage: %w", err)
	}
	closeOnError := func(err error) (*Repository, error) {
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close storage after open failure: %w", closeErr))
		}
		return nil, err
	}

	metadataStore, err := metadata.NewStore(db)
	if err != nil {
		return closeOnError(fmt.Errorf("create metadata store: %w", err))
	}
	storedMetadata, err := loadMetadata(ctx, metadataStore, config, candidate)
	if err != nil {
		return closeOnError(err)
	}
	if err := validateWriteLimits(config, storedMetadata.Chunking); err != nil {
		return closeOnError(err)
	}

	repo := &Repository{
		storage:          db,
		ingestionSlots:   makeSlotPool(config.MaxConcurrentIngestions),
		maintenanceSlots: makeSlotPool(config.MaxConcurrentMaintenance),
	}
	if err := repo.buildServices(contentHasher, config, storedMetadata); err != nil {
		return closeOnError(err)
	}
	return repo, nil
}

// RestoreAndValidate loads a backup stream into config.DataDir, then reopens and
// scrubs the restored repository before reporting success.
func RestoreAndValidate(ctx context.Context, config Config, backup io.Reader) error {
	config = applyDefaults(config)
	if backup == nil {
		return errors.New("backup reader is nil")
	}
	if err := validateConfig(config); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	db, err := storage.NewBadger(config.DataDir)
	if err != nil {
		return fmt.Errorf("open restore storage: %w", err)
	}
	restoreErr := db.Restore(ctx, backup)
	closeErr := db.Close()
	if restoreErr != nil {
		restoreErr = fmt.Errorf("load repository backup: %w", restoreErr)
		if closeErr != nil {
			return errors.Join(restoreErr, fmt.Errorf("close restore storage: %w", closeErr))
		}
		return restoreErr
	}
	if closeErr != nil {
		return fmt.Errorf("close restore storage: %w", closeErr)
	}

	repo, err := Open(ctx, config)
	if err != nil {
		return fmt.Errorf("open restored repository: %w", err)
	}
	issues, scrubErr := repo.Scrub(ctx)
	repoCloseErr := repo.Close()
	if scrubErr != nil {
		scrubErr = fmt.Errorf("scrub restored repository: %w", scrubErr)
		if repoCloseErr != nil {
			return errors.Join(scrubErr, fmt.Errorf("close restored repository: %w", repoCloseErr))
		}
		return scrubErr
	}
	if repoCloseErr != nil {
		return fmt.Errorf("close restored repository: %w", repoCloseErr)
	}
	if len(issues) > 0 {
		return &RestoreIntegrityError{Issues: issues}
	}
	return nil
}

func (r *Repository) buildServices(contentHasher hasher.Hasher, config Config, storedMetadata metadata.Metadata) error {
	fileChunker, err := chunker.NewCDC(chunker.Config{
		Algorithm:  storedMetadata.Chunking.Algorithm,
		MinSize:    storedMetadata.Chunking.MinSize,
		NormalSize: storedMetadata.Chunking.NormalSize,
		MaxSize:    storedMetadata.Chunking.MaxSize,
	})
	if err != nil {
		return fmt.Errorf("create chunker from repository metadata: %w", err)
	}
	casStore, err := cas.NewCAS(r.storage, contentHasher, cas.Config{MaxObjectSize: int64(storedMetadata.Chunking.MaxSize)})
	if err != nil {
		return fmt.Errorf("create CAS: %w", err)
	}
	maxManifestSize := manifestFixedSize + config.MaxNameBytes + manifestReferenceSize*config.MaxChunks
	manifestStore, err := file.NewManifestStore(r.storage, contentHasher, file.ManifestConfig{
		MaxManifestSize: maxManifestSize,
		MaxNameBytes:    config.MaxNameBytes,
		MaxChunks:       config.MaxChunks,
		MaxPageSize:     maintenancePageSize,
	})
	if err != nil {
		return fmt.Errorf("create manifest store: %w", err)
	}
	r.files, err = file.NewFileService(fileChunker, casStore, manifestStore, file.Config{
		MaxFileSize:  config.MaxFileSize,
		MaxChunks:    config.MaxChunks,
		MaxNameBytes: config.MaxNameBytes,
	})
	if err != nil {
		return fmt.Errorf("create file service: %w", err)
	}
	r.gc, err = maintenance.NewGarbageCollector(casStore, manifestStore, maintenancePageSize)
	if err != nil {
		return fmt.Errorf("create garbage collector: %w", err)
	}
	r.scrubber, err = maintenance.NewScrubber(casStore, manifestStore, maintenancePageSize)
	if err != nil {
		return fmt.Errorf("create scrubber: %w", err)
	}
	r.inspector, err = maintenance.NewInspector(casStore, manifestStore, maintenancePageSize)
	if err != nil {
		return fmt.Errorf("create inspector: %w", err)
	}
	return nil
}

// loadMetadata validates write limits before creating new metadata. For an
// existing repository, compatibility takes precedence over requested limits.
func loadMetadata(ctx context.Context, store *metadata.Store, config Config, candidate *metadata.Metadata) (metadata.Metadata, error) {
	stored, err := store.Load(ctx)
	if candidate != nil {
		if errors.Is(err, metadata.ErrRepositoryMetadataMissing) {
			if err := validateWriteLimits(config, candidate.Chunking); err != nil {
				return metadata.Metadata{}, err
			}
			stored, err = store.LoadOrCreate(ctx, *candidate)
		}
		if err == nil {
			err = stored.ValidateCompatibility(*candidate)
		}
	}
	if err != nil {
		return metadata.Metadata{}, fmt.Errorf("initialize repository metadata: %w", err)
	}
	return stored, nil
}

func validateConfig(config Config) error {
	if strings.TrimSpace(config.DataDir) == "" {
		return fmt.Errorf("%w: data directory must not be empty", ErrInvalidConfig)
	}
	if !config.HashAlgorithm.IsValid() {
		return fmt.Errorf("%w: unsupported hash algorithm", ErrInvalidConfig)
	}
	if config.MaxConcurrentIngestions <= 0 || config.MaxConcurrentMaintenance <= 0 {
		return fmt.Errorf("%w: concurrency limits must be greater than zero", ErrInvalidConfig)
	}
	if config.MaxFileSize <= 0 || config.MaxChunks <= 0 || config.MaxNameBytes <= 0 {
		return fmt.Errorf("%w: file, chunk count, and name limits must be greater than zero", ErrInvalidConfig)
	}
	if uint64(config.MaxChunks) > math.MaxUint32 || uint64(config.MaxNameBytes) > math.MaxUint32 {
		return fmt.Errorf("%w: manifest limits exceed encoded representation", ErrInvalidConfig)
	}
	maxInt := int(^uint(0) >> 1)
	if config.MaxChunks > (maxInt-manifestOverflowReserve-config.MaxNameBytes)/manifestReferenceSize {
		return fmt.Errorf("%w: manifest size overflows int", ErrInvalidConfig)
	}
	return nil
}

func applyDefaults(config Config) Config {
	if config.MaxConcurrentIngestions == 0 {
		config.MaxConcurrentIngestions = defaultIngestionLimit
	}
	if config.MaxConcurrentMaintenance == 0 {
		config.MaxConcurrentMaintenance = defaultMaintenanceLimit
	}
	return config
}

func validateWriteLimits(config Config, chunking metadata.Chunking) error {
	maxRepresentableFileSize := int64(config.MaxChunks) * int64(chunking.MinSize)
	if config.MaxFileSize > maxRepresentableFileSize {
		return fmt.Errorf(
			"%w: max_file_size=%d exceeds max_chunks=%d * repository min_chunk_size=%d",
			ErrInvalidConfig,
			config.MaxFileSize,
			config.MaxChunks,
			chunking.MinSize,
		)
	}
	return nil
}

func makeSlotPool(limit int) chan struct{} {
	slots := make(chan struct{}, limit)
	for i := 0; i < limit; i++ {
		slots <- struct{}{}
	}
	return slots
}

func acquireSlot(ctx context.Context, slots chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-slots:
		return nil
	}
}

func releaseSlot(slots chan struct{}) {
	slots <- struct{}{}
}

func (r *Repository) beginIngestion() {
	r.statsMu.Lock()
	r.stats.Ingestions++
	r.statsMu.Unlock()
}

func (r *Repository) endIngestion(readBytes int64) {
	r.statsMu.Lock()
	r.stats.Ingestions--
	r.stats.IngestionBytes -= readBytes
	r.statsMu.Unlock()
}

func (r *Repository) addIngestionBytes(n int) {
	r.statsMu.Lock()
	r.stats.IngestionBytes += int64(n)
	r.statsMu.Unlock()
}

func (r *Repository) beginMaintenance() {
	r.statsMu.Lock()
	r.stats.Maintenance++
	r.statsMu.Unlock()
}

func (r *Repository) endMaintenance() {
	r.statsMu.Lock()
	r.stats.Maintenance--
	r.statsMu.Unlock()
}

func (r *Repository) acquireMaintenanceSlot(ctx context.Context) (func(), error) {
	if err := acquireSlot(ctx, r.maintenanceSlots); err != nil {
		return nil, err
	}
	r.beginMaintenance()
	return func() {
		r.endMaintenance()
		releaseSlot(r.maintenanceSlots)
	}, nil
}

// InFlight reports current operation and byte gauges for observability.
func (r *Repository) InFlight() InFlightCounters {
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	return r.stats
}

func (r *Repository) Store(ctx context.Context, name string, reader io.Reader) (cid.CID, error) {
	if reader == nil {
		return cid.CID{}, file.ErrNilReader
	}
	if err := acquireSlot(ctx, r.ingestionSlots); err != nil {
		return cid.CID{}, err
	}
	defer releaseSlot(r.ingestionSlots)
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
	return r.files.Store(ctx, name, countedReader)
}

// Retrieve holds a shared repository lock until EOF, a terminal read error,
// or Close. Callers may stop early only by calling Close.
func (r *Repository) Retrieve(ctx context.Context, manifestCID cid.CID) (io.ReadCloser, *file.FileManifest, error) {
	r.mu.RLock()
	reader, manifest, err := r.files.Retrieve(ctx, manifestCID)
	if err != nil {
		r.mu.RUnlock()
		return nil, nil, err
	}
	return &lockedReader{ReadCloser: reader, unlock: r.mu.RUnlock}, manifest, nil
}

func (r *Repository) Delete(ctx context.Context, manifestCID cid.CID) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.files.Delete(ctx, manifestCID)
}

func (r *Repository) List(ctx context.Context, after *cid.CID, limit int) ([]file.StoredManifest, *cid.CID, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.files.List(ctx, after, limit)
}

func (r *Repository) RunGC(ctx context.Context, dryRun bool) (maintenance.GCReport, error) {
	release, err := r.acquireMaintenanceSlot(ctx)
	if err != nil {
		return maintenance.GCReport{}, err
	}
	defer release()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gc.Run(ctx, dryRun)
}

func (r *Repository) Scrub(ctx context.Context) ([]maintenance.ScrubIssue, error) {
	release, err := r.acquireMaintenanceSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.scrubber.Run(ctx)
}

// ScrubAllChunks streams findings under the exclusive scrub lock. The callback
// runs while the lock is held and must not call repository operations.
func (r *Repository) ScrubAllChunks(ctx context.Context, emit func(maintenance.ScrubIssue) error) (maintenance.ScrubReport, error) {
	release, err := r.acquireMaintenanceSlot(ctx)
	if err != nil {
		return maintenance.ScrubReport{}, err
	}
	defer release()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.scrubber.RunAllChunks(ctx, emit)
}

// ScrubManifest checks one manifest and its referenced chunks under the same
// exclusive lock as Scrub.
func (r *Repository) ScrubManifest(ctx context.Context, manifestCID cid.CID) ([]maintenance.ScrubIssue, error) {
	release, err := r.acquireMaintenanceSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.scrubber.RunManifest(ctx, manifestCID)
}

// Inspect holds an exclusive lock to report on a stable manifest and chunk set.
func (r *Repository) Inspect(ctx context.Context) (maintenance.InspectionReport, error) {
	release, err := r.acquireMaintenanceSlot(ctx)
	if err != nil {
		return maintenance.InspectionReport{}, err
	}
	defer release()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inspector.Inspect(ctx)
}

// Similarity holds an exclusive lock for consistent name resolution and comparison.
func (r *Repository) Similarity(ctx context.Context, a, b string) (maintenance.SimilarityReport, error) {
	release, err := r.acquireMaintenanceSlot(ctx)
	if err != nil {
		return maintenance.SimilarityReport{}, err
	}
	defer release()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inspector.Similarity(ctx, a, b)
}

// Backup uses an exclusive lock to provide one repository-wide temporal
// snapshot across manifests, chunks, and metadata during stream export.
func (r *Repository) Backup(ctx context.Context, writer io.Writer) error {
	release, err := r.acquireMaintenanceSlot(ctx)
	if err != nil {
		return err
	}
	defer release()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.storage.Backup(ctx, writer)
}

func (r *Repository) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeOnce.Do(func() {
		r.closeErr = r.storage.Close()
	})
	return r.closeErr
}

type lockedReader struct {
	io.ReadCloser
	unlock   func()
	once     sync.Once
	closeErr error
}

type countingReader struct {
	reader io.Reader
	onRead func(int)
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.onRead(n)
	}
	return n, err
}

func (r *lockedReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err != nil {
		_ = r.Close()
	}
	return n, err
}

func (r *lockedReader) Close() error {
	r.once.Do(func() {
		r.closeErr = r.ReadCloser.Close()
		r.unlock()
	})
	return r.closeErr
}
