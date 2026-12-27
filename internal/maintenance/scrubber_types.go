package maintenance

import (
	"errors"
	"math"

	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/progress"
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

type scrubProgress struct {
	reporter  progress.Reporter
	bytes     int64
	chunks    int64
	manifests int64
}

func (p *scrubProgress) emit(phase string) error {
	if p == nil || p.reporter == nil {
		return nil
	}
	return p.reporter(progress.Event{
		Operation: "scrub", Phase: phase, BytesProcessed: p.bytes,
		ChunksProcessed: p.chunks, ManifestsProcessed: p.manifests,
	})
}

func (p *scrubProgress) chunk(phase string, size int64) error {
	if p == nil || p.reporter == nil {
		return nil
	}
	if size > math.MaxInt64-p.bytes || p.chunks == math.MaxInt64 {
		return errors.New("scrub progress counter exceeds int64")
	}
	p.chunks++
	p.bytes += size
	return p.emit(phase)
}

func (p *scrubProgress) manifest() error {
	if p == nil || p.reporter == nil {
		return nil
	}
	if p.manifests == math.MaxInt64 {
		return errors.New("scrub manifest progress counter exceeds int64")
	}
	p.manifests++
	return p.emit("manifests")
}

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
