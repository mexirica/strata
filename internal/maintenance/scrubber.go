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

// ChunkReachability describes whether verified manifest roots reference a chunk.
type ChunkReachability string

const (
	ChunkReachable ChunkReachability = "reachable"
	ChunkOrphan    ChunkReachability = "orphan"
	ChunkUnknown   ChunkReachability = "unknown"
)

var (
	errNilScrubContext = errors.New("context is nil")
	errNilScrubEmitter = errors.New("finding callback is nil")
)

type ScrubIssue struct {
	Kind         IssueKind
	ManifestCID  *cid.CID
	ChunkCID     *cid.CID
	Err          error
	Reachability ChunkReachability
}

func (i ScrubIssue) String() string {
	result := "kind=" + i.Kind.String()
	if i.ManifestCID != nil {
		result += " manifest=" + i.ManifestCID.String()
	}
	if i.ChunkCID != nil {
		result += " chunk=" + i.ChunkCID.String()
	}
	if i.Reachability != "" {
		result += " reachability=" + string(i.Reachability)
	}
	if i.Err != nil {
		result += " error=" + i.Err.Error()
	}
	return result
}

// ScrubReport counts physical chunks separately from per-manifest findings.
// Unknown chunks may be referenced by an unreadable manifest.
type ScrubReport struct {
	ManifestsScanned     int
	ChunksScanned        int
	ReachableChunks      int
	OrphanChunks         int
	UnknownChunks        int
	ReachableDamage      int
	OrphanDamage         int
	UnknownDamage        int
	Issues               int
	ReachabilityComplete bool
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
		return nil, errNilScrubContext
	}

	var issues []ScrubIssue
	collect := func(issue ScrubIssue) error {
		issues = append(issues, issue)
		return nil
	}
	_, _, err := s.walkManifests(ctx, nil, collect)
	return issues, err
}

// RunManifest inspects one manifest and its referenced chunks without listing
// manifests. An absent target returns storage.ErrNotFound, not a finding.
func (s *Scrubber) RunManifest(ctx context.Context, manifestCID cid.CID) ([]ScrubIssue, error) {
	if ctx == nil {
		return nil, errNilScrubContext
	}
	if !manifestCID.IsValid() {
		return nil, cid.ErrInvalidCID
	}
	return s.inspectManifest(ctx, manifestCID)
}

// RunAllChunks verifies manifest references and every physical chunk. emit is
// synchronous and must not retain all findings if bounded memory is required.
// Temporary reachability state is disk-backed and removed on every exit path.
// Callers must exclude mutations for the entire run. No repository data changes.
func (s *Scrubber) RunAllChunks(ctx context.Context, emit func(ScrubIssue) error) (report ScrubReport, err error) {
	if ctx == nil {
		return report, errNilScrubContext
	}
	if emit == nil {
		return report, errNilScrubEmitter
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	record := func(issue ScrubIssue) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := emit(issue); err != nil {
			return err
		}
		report.Issues++
		return nil
	}
	err = storage.WithTemporaryObjectSet(func(referenced storage.ReachabilitySet) error {
		mark := func(chunkCID cid.CID) error {
			return referenced.Add(ctx, chunkCID.Bytes())
		}
		manifestFinding := func(issue ScrubIssue) error {
			if issue.ChunkCID != nil {
				issue.Reachability = ChunkReachable
			}
			return record(issue)
		}
		var err error
		report.ManifestsScanned, report.ReachabilityComplete, err = s.walkManifests(ctx, mark, manifestFinding)
		if err != nil {
			return err
		}
		return s.inspectPhysicalChunks(ctx, referenced, &report, record)
	})
	return report, err
}

func (s *Scrubber) walkManifests(ctx context.Context, mark func(cid.CID) error, emit func(ScrubIssue) error) (scanned int, complete bool, err error) {
	complete = true
	var cursor *cid.CID
	for {
		manifests, next, err := s.manifestStore.ListManifestCIDs(ctx, cursor, s.pageSize)
		if err != nil {
			return scanned, false, err
		}
		for _, manifestCID := range manifests {
			readable, err := s.walkManifest(ctx, manifestCID, true, mark, emit)
			if err != nil {
				return scanned, false, err
			}
			scanned++
			complete = complete && readable
		}
		if next == nil {
			return scanned, complete, nil
		}
		cursor = next
	}
}

func (s *Scrubber) inspectPhysicalChunks(ctx context.Context, referenced storage.ReachabilitySet, report *ScrubReport, emit func(ScrubIssue) error) error {
	var cursor *cid.CID
	for {
		chunks, next, err := s.cas.ListChunks(ctx, cursor, s.pageSize)
		if err != nil {
			return err
		}
		for _, chunkCID := range chunks {
			reachable, err := referenced.Contains(ctx, chunkCID.Bytes())
			if err != nil {
				return err
			}
			err = s.cas.Verify(ctx, chunkCID)
			if err != nil && !errors.Is(err, cas.ErrCorruptedChunk) {
				return fmt.Errorf("verify physical chunk %s: %w", chunkCID, err)
			}
			report.ChunksScanned++
			if reachable {
				report.ReachableChunks++
				// Manifest inspection already emitted the affected file findings.
				if err != nil {
					report.ReachableDamage++
				}
				continue
			}
			classification := ChunkOrphan
			if report.ReachabilityComplete {
				report.OrphanChunks++
				if err != nil {
					report.OrphanDamage++
				}
			} else {
				classification = ChunkUnknown
				report.UnknownChunks++
				if err != nil {
					report.UnknownDamage++
				}
			}
			if err == nil {
				continue
			}
			value := chunkCID
			if err := emit(ScrubIssue{Kind: IssueCorruptedChunk, ChunkCID: &value, Reachability: classification, Err: err}); err != nil {
				return err
			}
		}
		if next == nil {
			return nil
		}
		cursor = next
	}
}

func (s *Scrubber) inspectManifest(ctx context.Context, manifestCID cid.CID) ([]ScrubIssue, error) {
	var issues []ScrubIssue
	_, err := s.walkManifest(ctx, manifestCID, false, nil, func(issue ScrubIssue) error {
		issues = append(issues, issue)
		return nil
	})
	return issues, err
}

// walkManifest marks only verified references and reports whether the root was readable.
func (s *Scrubber) walkManifest(ctx context.Context, manifestCID cid.CID, listed bool, mark func(cid.CID) error, emit func(ScrubIssue) error) (bool, error) {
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
			return false, fmt.Errorf("read manifest %s: %w", manifestCID, err)
		}
		return false, emit(ScrubIssue{Kind: kind, ManifestCID: &manifestCID, Err: err})
	}

	var size int64
	for _, chunkReference := range manifest.Chunks {
		if mark != nil {
			if err := mark(chunkReference.CID); err != nil {
				return true, err
			}
		}
		chunk, err := s.cas.Get(ctx, chunkReference.CID)
		if err != nil {
			kind := IssueCorruptedChunk
			if errors.Is(err, storage.ErrNotFound) {
				kind = IssueMissingChunk
			} else if !errors.Is(err, cas.ErrCorruptedChunk) {
				return true, fmt.Errorf("read chunk %s for manifest %s: %w", chunkReference.CID, manifestCID, err)
			}
			chunkValue := chunkReference.CID
			if err := emit(ScrubIssue{Kind: kind, ManifestCID: &manifestCID, ChunkCID: &chunkValue, Err: err}); err != nil {
				return true, err
			}
			continue
		}
		if uint64(len(chunk)) != chunkReference.Size {
			chunkValue := chunkReference.CID
			if err := emit(ScrubIssue{
				Kind:        IssueChunkSizeMismatch,
				ManifestCID: &manifestCID,
				ChunkCID:    &chunkValue,
				Err:         fmt.Errorf("%w: chunk size is %d, reference declares %d", file.ErrChunkSizeMismatch, len(chunk), chunkReference.Size),
			}); err != nil {
				return true, err
			}
		}
		size += int64(len(chunk))
	}
	if size != manifest.Size {
		return true, emit(ScrubIssue{
			Kind:        IssueManifestSizeMismatch,
			ManifestCID: &manifestCID,
			Err:         fmt.Errorf("manifest size is %d, chunks total %d", manifest.Size, size),
		})
	}
	return true, nil
}
