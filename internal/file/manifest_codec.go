package file

import (
	"encoding/binary"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/content/hasher"
)

// decodeVerified checks the hash using the CID's algorithm before parsing any
// fields, independently of the hasher configured for new writes.
func (s *ManifestStore) decodeVerified(valueCID cid.CID, data []byte) (FileManifest, error) {
	verifier, err := hasher.ForAlgorithm(valueCID.Algorithm())
	if err != nil {
		return FileManifest{}, fmt.Errorf("%w: %w", ErrInvalidManifest, err)
	}
	if verifier.Hash(data) != valueCID {
		return FileManifest{}, ErrCorruptedManifest
	}
	return s.decode(data)
}

// encode validates the manifest and serializes it using the canonical manifest
// v1 binary layout: domain, version, name, file size, chunk count, and ordered
// CID-and-size chunk references. It rejects field and encoded-size overflows
// before allocating the output buffer.
func (s *ManifestStore) encode(manifest FileManifest) ([]byte, error) {
	if err := s.validateForWrite(manifest); err != nil {
		return nil, err
	}
	if uint64(len(manifest.Name)) > math.MaxUint32 ||
		uint64(len(manifest.Chunks)) > math.MaxUint32 {
		return nil, fmt.Errorf("%w: field count overflow", ErrInvalidManifest)
	}

	baseSize := int64(len(manifestDomain)) + manifestFieldsSize + int64(len(manifest.Name))

	if int64(len(manifest.Chunks)) >
		(math.MaxInt64-baseSize)/chunkReferenceEncodedSize {
		return nil, fmt.Errorf("%w: encoded size overflow", ErrInvalidManifest)
	}

	total := baseSize +
		int64(len(manifest.Chunks))*chunkReferenceEncodedSize

	if total > int64(s.config.MaxManifestSize) {
		return nil, fmt.Errorf(
			"%w: encoded size %d exceeds %d",
			ErrInvalidManifest,
			total,
			s.config.MaxManifestSize,
		)
	}

	data := make([]byte, int(total))
	offset := copy(data, manifestDomain)

	binary.BigEndian.PutUint16(data[offset:], manifest.Version)
	offset += manifestVersionSize

	binary.BigEndian.PutUint32(data[offset:], uint32(len(manifest.Name)))
	offset += manifestNameLengthSize

	offset += copy(data[offset:], manifest.Name)

	binary.BigEndian.PutUint64(data[offset:], uint64(manifest.Size))
	offset += manifestSizeFieldSize

	binary.BigEndian.PutUint32(data[offset:], uint32(len(manifest.Chunks)))
	offset += manifestChunkCountSize

	for _, chunk := range manifest.Chunks {
		offset += copy(data[offset:], chunk.CID.Bytes())

		binary.BigEndian.PutUint64(data[offset:], uint64(chunk.Size))
		offset += manifestSizeFieldSize
	}

	return data, nil
}

// decode validates the canonical layout and exact reference count before
// allocating chunks. Read validity is structural, not bounded by write limits.
func (s *ManifestStore) decode(data []byte) (FileManifest, error) {
	minimum := len(manifestDomain) + manifestFieldsSize

	if len(data) < minimum {
		return FileManifest{}, fmt.Errorf("%w: encoded size %d", ErrInvalidManifest, len(data))
	}
	if string(data[:len(manifestDomain)]) != string(manifestDomain) {
		return FileManifest{}, fmt.Errorf("%w: invalid domain", ErrInvalidManifest)
	}
	offset := len(manifestDomain)
	version := binary.BigEndian.Uint16(data[offset:])
	offset += manifestVersionSize
	if version != CurrentVersion {
		return FileManifest{}, fmt.Errorf("%w: %d", ErrUnsupportedVersion, version)
	}
	nameLength := uint64(binary.BigEndian.Uint32(data[offset:]))
	offset += manifestNameLengthSize
	if nameLength == 0 || nameLength > uint64(len(data)-offset) {
		return FileManifest{}, fmt.Errorf("%w: invalid name length %d", ErrInvalidManifest, nameLength)
	}
	nameEnd := offset + int(nameLength)
	nameBytes := data[offset:nameEnd]
	if !utf8.Valid(nameBytes) {
		return FileManifest{}, fmt.Errorf("%w: name is not valid UTF-8", ErrInvalidManifest)
	}
	offset = nameEnd
	if len(data)-offset < manifestTrailerSize {
		return FileManifest{}, fmt.Errorf("%w: truncated size or chunk count", ErrInvalidManifest)
	}
	size := binary.BigEndian.Uint64(data[offset:])
	offset += manifestSizeFieldSize
	if size > math.MaxInt64 {
		return FileManifest{}, fmt.Errorf("%w: file size overflows int64", ErrInvalidManifest)
	}
	chunkCount := uint64(binary.BigEndian.Uint32(data[offset:]))
	offset += manifestChunkCountSize
	referencesSize := chunkCount * uint64(chunkReferenceEncodedSize)
	if referencesSize != uint64(len(data)-offset) {
		return FileManifest{}, fmt.Errorf("%w: encoded length mismatch", ErrInvalidManifest)
	}
	chunks := make([]ChunkReference, int(chunkCount))
	for index := range chunks {
		chunkCID, err := cid.ParseCIDBytes(data[offset : offset+manifestCIDSize])
		if err != nil {
			return FileManifest{}, fmt.Errorf("%w: chunk %d: %w", ErrInvalidManifest, index, err)
		}
		offset += manifestCIDSize
		chunkSize := binary.BigEndian.Uint64(data[offset:])
		offset += manifestSizeFieldSize
		chunks[index] = ChunkReference{CID: chunkCID, Size: chunkSize}
	}
	manifest := FileManifest{Version: version, Name: string(nameBytes), Size: int64(size), Chunks: chunks}
	if err := validateDecoded(manifest); err != nil {
		return FileManifest{}, err
	}
	return manifest, nil
}

func (s *ManifestStore) validateForWrite(manifest FileManifest) error {
	if err := validateDecoded(manifest); err != nil {
		return err
	}
	if len(manifest.Name) > s.config.MaxNameBytes {
		return fmt.Errorf("%w: name exceeds %d bytes", ErrInvalidManifest, s.config.MaxNameBytes)
	}
	if len(manifest.Chunks) > s.config.MaxChunks {
		return fmt.Errorf("%w: chunk count exceeds %d", ErrInvalidManifest, s.config.MaxChunks)
	}
	return nil
}

func validateDecoded(manifest FileManifest) error {
	if manifest.Version != CurrentVersion {
		return fmt.Errorf("%w: %d", ErrUnsupportedVersion, manifest.Version)
	}
	if len(manifest.Name) == 0 || !utf8.ValidString(manifest.Name) {
		return fmt.Errorf("%w: invalid name", ErrInvalidManifest)
	}
	if manifest.Size < 0 {
		return fmt.Errorf("%w: negative file size", ErrInvalidManifest)
	}
	var reconstructedSize uint64
	for index, chunk := range manifest.Chunks {
		if !chunk.CID.IsValid() {
			return fmt.Errorf("%w: chunk %d has invalid CID", ErrInvalidManifest, index)
		}
		if chunk.Size == 0 {
			return fmt.Errorf("%w: chunk %d has zero size", ErrInvalidManifest, index)
		}
		if chunk.Size > uint64(math.MaxInt64)-reconstructedSize {
			return fmt.Errorf("%w: reconstructed file size overflows int64", ErrInvalidManifest)
		}
		reconstructedSize += chunk.Size
	}
	if reconstructedSize != uint64(manifest.Size) {
		return fmt.Errorf(
			"%w: file size %d does not match chunks total %d",
			ErrInvalidManifest,
			manifest.Size,
			reconstructedSize,
		)
	}
	return nil
}

func cidFromKey(key []byte) (cid.CID, error) {
	if len(key) != len(manifestPrefix)+manifestCIDSize || string(key[:len(manifestPrefix)]) != string(manifestPrefix) {
		return cid.CID{}, fmt.Errorf("%w: invalid storage key", ErrCorruptedManifest)
	}
	valueCID, err := cid.ParseCIDBytes(key[len(manifestPrefix):])
	if err != nil {
		return cid.CID{}, fmt.Errorf("%w: %w", ErrCorruptedManifest, err)
	}
	return valueCID, nil
}
