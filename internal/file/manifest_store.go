// Package file stores and retrieves files and their manifests.
package file

import (
	"context"
	"errors"
	"fmt"

	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/content/hasher"
	"github.com/mexirica/strata/internal/storage"
)

const (
	CurrentVersion            uint16 = 1
	manifestCIDSize                  = 34
	manifestVersionSize              = 2
	manifestNameLengthSize           = 4
	manifestSizeFieldSize            = 8
	manifestChunkCountSize           = 4
	manifestTrailerSize              = manifestSizeFieldSize + manifestChunkCountSize
	manifestFieldsSize               = manifestVersionSize + manifestNameLengthSize + manifestTrailerSize
	chunkReferenceEncodedSize int64  = manifestCIDSize + manifestSizeFieldSize
)

var (
	ErrInvalidManifestConfig = errors.New("invalid manifest store config")
	ErrInvalidManifest       = errors.New("invalid manifest")
	ErrUnsupportedVersion    = errors.New("unsupported manifest version")
	ErrCorruptedManifest     = errors.New("corrupted manifest")
)

var (
	manifestDomain = []byte("strata-manifest\x00")
	manifestPrefix = []byte("manifest:")
)

type ManifestConfig struct {
	MaxManifestSize int
	MaxNameBytes    int
	MaxChunks       int
	MaxPageSize     int
}

type ManifestStore struct {
	storage storage.ObjectStorage
	hasher  hasher.Hasher
	config  ManifestConfig
}

type FileManifest struct {
	Version uint16
	Name    string
	Size    int64
	Chunks  []ChunkReference
}

type ChunkReference struct {
	CID  cid.CID
	Size uint64
}

type StoredManifest struct {
	CID      cid.CID
	Manifest FileManifest
}

func NewManifestStore(store storage.ObjectStorage, defaultHasher hasher.Hasher, config ManifestConfig) (*ManifestStore, error) {
	if store == nil {
		return nil, fmt.Errorf("%w: storage is nil", ErrInvalidManifestConfig)
	}
	if defaultHasher == nil {
		return nil, fmt.Errorf("%w: hasher is nil", ErrInvalidManifestConfig)
	}
	if config.MaxManifestSize <= len(manifestDomain)+manifestFieldsSize || config.MaxNameBytes <= 0 || config.MaxChunks <= 0 || config.MaxPageSize <= 0 {
		return nil, fmt.Errorf("%w: all limits must be greater than zero", ErrInvalidManifestConfig)
	}
	return &ManifestStore{storage: store, hasher: defaultHasher, config: config}, nil
}

func manifestKey(valueCID cid.CID) []byte {
	return append(append([]byte(nil), manifestPrefix...), valueCID.Bytes()...)
}

func (s *ManifestStore) Put(ctx context.Context, manifest FileManifest) (cid.CID, error) {
	data, err := s.encode(manifest)
	if err != nil {
		return cid.CID{}, err
	}
	valueCID := s.hasher.Hash(data)
	if _, err := s.storage.PutIfNotExists(ctx, manifestKey(valueCID), data); err != nil {
		if errors.Is(err, storage.ErrContentMismatch) {
			return cid.CID{}, fmt.Errorf("%w: %w", ErrCorruptedManifest, err)
		}
		return cid.CID{}, err
	}
	return valueCID, nil
}

func (s *ManifestStore) Get(ctx context.Context, valueCID cid.CID) (FileManifest, error) {
	if !valueCID.IsValid() {
		return FileManifest{}, fmt.Errorf("%w: invalid CID", ErrInvalidManifest)
	}
	data, err := s.storage.Get(ctx, manifestKey(valueCID))
	if err != nil {
		return FileManifest{}, err
	}
	return s.decodeVerified(valueCID, data)
}

func (s *ManifestStore) Delete(ctx context.Context, valueCID cid.CID) error {
	if !valueCID.IsValid() {
		return fmt.Errorf("%w: invalid CID", ErrInvalidManifest)
	}
	return s.storage.Delete(ctx, manifestKey(valueCID))
}

func (s *ManifestStore) ListManifests(ctx context.Context, after *cid.CID, limit int) ([]StoredManifest, *cid.CID, error) {
	afterKey, err := s.pageStartKey(after, limit)
	if err != nil {
		return nil, nil, err
	}
	objects, nextKey, err := s.storage.ListPage(ctx, manifestPrefix, afterKey, limit)
	if err != nil {
		return nil, nil, err
	}
	manifests := make([]StoredManifest, 0, len(objects))
	for _, object := range objects {
		valueCID, err := cidFromKey(object.Key)
		if err != nil {
			return nil, nil, err
		}
		manifest, err := s.decodeVerified(valueCID, object.Value)
		if err != nil {
			return nil, nil, err
		}
		manifests = append(manifests, StoredManifest{CID: valueCID, Manifest: manifest})
	}
	next, err := manifestCursor(nextKey)
	if err != nil {
		return nil, nil, err
	}
	return manifests, next, nil
}

func (s *ManifestStore) ListManifestCIDs(ctx context.Context, after *cid.CID, limit int) ([]cid.CID, *cid.CID, error) {
	afterKey, err := s.pageStartKey(after, limit)
	if err != nil {
		return nil, nil, err
	}
	keys, nextKey, err := s.storage.ListKeysPage(ctx, manifestPrefix, afterKey, limit)
	if err != nil {
		return nil, nil, err
	}
	manifestCIDs := make([]cid.CID, 0, len(keys))
	for _, key := range keys {
		manifestCID, err := cidFromKey(key)
		if err != nil {
			return nil, nil, err
		}
		manifestCIDs = append(manifestCIDs, manifestCID)
	}
	next, err := manifestCursor(nextKey)
	if err != nil {
		return nil, nil, err
	}
	return manifestCIDs, next, nil
}

func (s *ManifestStore) pageStartKey(after *cid.CID, limit int) ([]byte, error) {
	if limit <= 0 || limit > s.config.MaxPageSize {
		return nil, fmt.Errorf("%w: page size must be between 1 and %d", ErrInvalidManifest, s.config.MaxPageSize)
	}
	if after == nil {
		return nil, nil
	}
	if !after.IsValid() {
		return nil, fmt.Errorf("%w: invalid cursor CID", ErrInvalidManifest)
	}
	return manifestKey(*after), nil
}

func manifestCursor(key []byte) (*cid.CID, error) {
	if len(key) == 0 {
		return nil, nil
	}
	valueCID, err := cidFromKey(key)
	if err != nil {
		return nil, err
	}
	return &valueCID, nil
}
