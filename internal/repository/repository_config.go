package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/mexirica/strata/internal/repository/metadata"
)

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
		if candidate == nil && errors.Is(err, metadata.ErrRepositoryMetadataMissing) {
			return metadata.Metadata{}, uninitializedRepositoryError()
		}
		return metadata.Metadata{}, fmt.Errorf("initialize repository metadata: %w", err)
	}
	return stored, nil
}

func uninitializedRepositoryError() error {
	return fmt.Errorf("%w: run `strata init` first", metadata.ErrRepositoryMetadataMissing)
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
