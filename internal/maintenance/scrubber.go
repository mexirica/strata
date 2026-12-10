package maintenance

import (
	"context"
	"errors"
	"fmt"

	"github.com/mexirica/strata/internal/content/cas"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/file"
	"github.com/mexirica/strata/internal/storage"
)

type IssueKind uint8

const (
	IssueCorruptedManifest IssueKind = iota + 1
	IssueMissingChunk
	IssueCorruptedChunk
	IssueManifestSizeMismatch
	IssueChunkSizeMismatch
	IssueInvalidManifest
	IssueUnsupportedManifestVersion
)

func (k IssueKind) String() string {
	switch k {
	case IssueCorruptedManifest:
		return "corrupted_manifest"
	case IssueInvalidManifest:
		return "invalid_manifest"
	case IssueUnsupportedManifestVersion:
		return "unsupported_manifest_version"
	case IssueMissingChunk:
		return "missing_chunk"
	case IssueCorruptedChunk:
		return "corrupted_chunk"
	case IssueManifestSizeMismatch:
		return "manifest_size_mismatch"
	case IssueChunkSizeMismatch:
		return "chunk_size_mismatch"
	default:
		return "unknown"
	}
}

type ScrubIssue struct {
	Kind        IssueKind
	ManifestCID *cid.CID
	ChunkCID    *cid.CID
	Err         error
}

func (i ScrubIssue) String() string {
	result := "kind=" + i.Kind.String()
	if i.ManifestCID != nil {
		result += " manifest=" + i.ManifestCID.String()
	}
	if i.ChunkCID != nil {
		result += " chunk=" + i.ChunkCID.String()
	}
	if i.Err != nil {
		result += " error=" + i.Err.Error()
	}
	return result
}

type Scrubber struct {
	cas           *cas.CAS
	manifestStore *file.ManifestStore
	pageSize      int
}

func NewScrubber(casStore *cas.CAS, manifestStore *file.ManifestStore, pageSize int) (*Scrubber, error) {
	if casStore == nil || manifestStore == nil || pageSize <= 0 {
		return nil, fmt.Errorf("%w: dependencies must not be nil and page size must be greater than zero", ErrInvalidConfig)
	}
	return &Scrubber{cas: casStore, manifestStore: manifestStore, pageSize: pageSize}, nil
}

// Run records integrity diagnostics and continues scanning. Operational errors
// abort the scan while retaining prior issues. Repository callers hold an
// exclusive lock for the complete run; lower-level calls rely on paged reads.
func (s *Scrubber) Run(ctx context.Context) ([]ScrubIssue, error) {
	if ctx == nil {
		return nil, errors.New("context is nil")
	}

	var issues []ScrubIssue
	var cursor *cid.CID
	for {
		manifestCIDs, next, err := s.manifestStore.ListManifestCIDs(ctx, cursor, s.pageSize)
		if err != nil {
			return issues, err
		}
		for _, manifestCID := range manifestCIDs {
			manifestIssues, err := s.inspectManifest(ctx, manifestCID, true)
			issues = append(issues, manifestIssues...)
			if err != nil {
				return issues, err
			}
		}
		if next == nil {
			break
		}
		cursor = next
	}
	return issues, nil
}

// RunManifest inspects one manifest and its referenced chunks without listing
// manifests. An absent target returns storage.ErrNotFound, not a finding.
func (s *Scrubber) RunManifest(ctx context.Context, manifestCID cid.CID) ([]ScrubIssue, error) {
	if ctx == nil {
		return nil, errors.New("context is nil")
	}
	if !manifestCID.IsValid() {
		return nil, cid.ErrInvalidCID
	}
	return s.inspectManifest(ctx, manifestCID, false)
}

// inspectManifest compares verified chunk lengths individually and in total.
// Missing or corrupt chunks do not contribute bytes to the reconstructed size.
func (s *Scrubber) inspectManifest(ctx context.Context, manifestCID cid.CID, listed bool) ([]ScrubIssue, error) {
	manifest, err := s.manifestStore.Get(ctx, manifestCID)
	if err != nil {
		var kind IssueKind
		switch {
		case errors.Is(err, file.ErrCorruptedManifest), listed && errors.Is(err, storage.ErrNotFound):
			kind = IssueCorruptedManifest
		case errors.Is(err, file.ErrUnsupportedVersion):
			kind = IssueUnsupportedManifestVersion
		case errors.Is(err, file.ErrInvalidManifest):
			kind = IssueInvalidManifest
		default:
			return nil, fmt.Errorf("read manifest %s: %w", manifestCID, err)
		}
		return []ScrubIssue{{Kind: kind, ManifestCID: &manifestCID, Err: err}}, nil
	}

	var issues []ScrubIssue
	var size int64
	for _, chunkReference := range manifest.Chunks {
		chunk, err := s.cas.Get(ctx, chunkReference.CID)
		if err != nil {
			kind := IssueCorruptedChunk
			if errors.Is(err, storage.ErrNotFound) {
				kind = IssueMissingChunk
			} else if !errors.Is(err, cas.ErrCorruptedChunk) {
				return issues, fmt.Errorf("read chunk %s for manifest %s: %w", chunkReference.CID, manifestCID, err)
			}
			manifestValue, chunkValue := manifestCID, chunkReference.CID
			issues = append(issues, ScrubIssue{Kind: kind, ManifestCID: &manifestValue, ChunkCID: &chunkValue, Err: err})
			continue
		}
		if uint64(len(chunk)) != chunkReference.Size {
			manifestValue, chunkValue := manifestCID, chunkReference.CID
			issues = append(issues, ScrubIssue{
				Kind:        IssueChunkSizeMismatch,
				ManifestCID: &manifestValue,
				ChunkCID:    &chunkValue,
				Err:         fmt.Errorf("%w: chunk size is %d, reference declares %d", file.ErrChunkSizeMismatch, len(chunk), chunkReference.Size),
			})
		}
		size += int64(len(chunk))
	}
	if size != manifest.Size {
		manifestValue := manifestCID
		issues = append(issues, ScrubIssue{
			Kind:        IssueManifestSizeMismatch,
			ManifestCID: &manifestValue,
			Err:         fmt.Errorf("manifest size is %d, chunks total %d", manifest.Size, size),
		})
	}
	return issues, nil
}
