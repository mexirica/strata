// Package repository opens and composes a Strata repository.
package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	ErrInvalidConfig   = errors.New("invalid repository config")
	ErrAlreadyInUse    = errors.New("repository is already in use")
	ErrShuttingDown    = errors.New("repository is shutting down")
	ErrClosed          = errors.New("repository is closed")
	ErrShutdownTimeout = errors.New("repository shutdown timed out")
)

type Config struct {
	DataDir                  string
	HashAlgorithm            cid.Algorithm
	MaxFileSize              int64
	MaxChunks                int
	MaxNameBytes             int
	MaxConcurrentIngestions  int
	MaxConcurrentMaintenance int
	// StorageWarning, if set, receives storage backend warnings without keys or
	// paths. It may be called concurrently and must not call Repository operations.
	StorageWarning func(event string)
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
	config           Config
	metadata         metadata.Metadata
	readOnly         bool
	ingestionSlots   chan struct{}
	maintenanceSlots chan struct{}
	lifecycle        lifecycle
	metrics          metrics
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
	return open(ctx, config.Config, &repoMetadata, false)
}

// Open requires existing metadata and uses its chunking policy, not process
// defaults. The returned Repository owns storage and must be closed by the caller.
func Open(ctx context.Context, config Config) (*Repository, error) {
	config = applyDefaults(config)
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	if err := requireExistingRepository(config.DataDir); err != nil {
		return nil, err
	}
	return open(ctx, config, nil, false)
}

func requireExistingRepository(dataDir string) error {
	entries, err := os.ReadDir(dataDir)
	if errors.Is(err, os.ErrNotExist) || err == nil && len(entries) == 0 {
		return uninitializedRepositoryError()
	}
	if err != nil {
		return fmt.Errorf("inspect repository directory %q: %w", dataDir, err)
	}
	return nil
}

// OpenReadOnly requires an existing repository and never rewrites its files.
// Recovery requiring writes must be completed through a normal Open first.
func OpenReadOnly(ctx context.Context, config Config) (*Repository, error) {
	config = applyDefaults(config)
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	return open(ctx, config, nil, true)
}

func open(ctx context.Context, config Config, candidate *metadata.Metadata, readOnly bool) (*Repository, error) {
	contentHasher, err := hasher.ForAlgorithm(config.HashAlgorithm)
	if err != nil {
		return nil, fmt.Errorf("create hasher: %w", err)
	}

	openStorage := storage.NewBadger
	if readOnly {
		openStorage = storage.NewReadOnlyBadger
	}
	db, err := openStorage(config.DataDir, storage.WithWarningHandler(config.StorageWarning))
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
		config:           config,
		metadata:         storedMetadata,
		readOnly:         readOnly,
		ingestionSlots:   makeSlotPool(config.MaxConcurrentIngestions),
		maintenanceSlots: makeSlotPool(config.MaxConcurrentMaintenance),
		lifecycle: lifecycle{
			state:          stateAccepting,
			shutdownSignal: make(chan struct{}),
			closedSignal:   make(chan struct{}),
		},
	}
	repo.lifecycle.cond = sync.NewCond(&repo.lifecycle.mu)
	if err := repo.buildServices(contentHasher, config, storedMetadata); err != nil {
		return closeOnError(err)
	}
	return repo, nil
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
