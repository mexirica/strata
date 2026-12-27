package maintenance

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/mexirica/strata/internal/content/cas"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/file"
	"github.com/mexirica/strata/internal/storage"
)

const inspectionRankLimit = 3

var (
	ErrAmbiguousObject = errors.New("ambiguous object name")
	ErrMissingChunk    = errors.New("missing referenced chunk")
)

type InspectionReport struct {
	LogicalBytes       int64                 `json:"logical_bytes"`
	PhysicalBytes      int64                 `json:"physical_bytes"`
	SavedBytes         int64                 `json:"saved_bytes"`
	DeduplicationRatio *float64              `json:"deduplication_ratio"`
	TotalObjects       int64                 `json:"total_objects"`
	UniqueChunks       int64                 `json:"unique_chunks"`
	SharedChunks       int64                 `json:"shared_chunks"`
	MostDeduplicated   []ObjectDeduplication `json:"most_deduplicated"`
}

type ObjectDeduplication struct {
	Name          string  `json:"name"`
	CID           string  `json:"cid"`
	Deduplication float64 `json:"deduplication_percent"`
}

type SimilarityReport struct {
	FileA         string  `json:"file_a"`
	FileB         string  `json:"file_b"`
	CIDA          string  `json:"cid_a"`
	CIDB          string  `json:"cid_b"`
	SharedChunks  int     `json:"shared_chunks"`
	UniqueChunksA int     `json:"unique_chunks_a"`
	UniqueChunksB int     `json:"unique_chunks_b"`
	SharedBytes   int64   `json:"shared_bytes"`
	SharedContent float64 `json:"shared_content_percent"`
}

// Inspector reads verified metadata and chunk payloads without changing the repository.
type Inspector struct {
	chunks    *cas.CAS
	manifests *file.ManifestStore
	pageSize  int
}

// NewInspector requires both stores and a positive page size.
func NewInspector(chunks *cas.CAS, manifests *file.ManifestStore, pageSize int) (*Inspector, error) {
	if chunks == nil || manifests == nil {
		return nil, fmt.Errorf("%w: chunk and manifest stores must not be nil", ErrInvalidConfig)
	}
	if pageSize <= 0 {
		return nil, fmt.Errorf("%w: page size must be greater than zero", ErrInvalidConfig)
	}
	return &Inspector{chunks: chunks, manifests: manifests, pageSize: pageSize}, nil
}

func (i *Inspector) Inspect(ctx context.Context) (InspectionReport, error) {
	return i.inspect(ctx, true)
}

// Summary verifies and counts manifests and stored chunks without ranking objects.
func (i *Inspector) Summary(ctx context.Context) (InspectionReport, error) {
	return i.inspect(ctx, false)
}

func (i *Inspector) inspect(ctx context.Context, rank bool) (InspectionReport, error) {
	report := InspectionReport{MostDeduplicated: []ObjectDeduplication{}}
	if err := ctx.Err(); err != nil {
		return InspectionReport{}, err
	}
	err := storage.WithTemporaryObjectStore(func(index storage.ObjectStorage) error {
		if err := i.indexChunks(ctx, index, &report); err != nil {
			return err
		}
		if err := i.countChunkReferences(ctx, index, &report); err != nil {
			return err
		}
		if rank {
			return i.rankObjects(ctx, index, &report)
		}
		return nil
	})
	if err != nil {
		return InspectionReport{}, err
	}
	report.SavedBytes = report.LogicalBytes - report.PhysicalBytes
	if report.PhysicalBytes > 0 {
		ratio := float64(report.LogicalBytes) / float64(report.PhysicalBytes)
		report.DeduplicationRatio = &ratio
	}
	return report, nil
}

func (i *Inspector) countChunkReferences(ctx context.Context, index storage.ObjectStorage, report *InspectionReport) error {
	return i.walkManifests(ctx, func(_ cid.CID, manifest file.FileManifest) error {
		if err := addBytes(&report.LogicalBytes, manifest.Size); err != nil {
			return err
		}
		report.TotalObjects++

		chunkSizes, err := distinctChunks(ctx, manifest)
		if err != nil {
			return err
		}
		for id, size := range chunkSizes {
			key := id.Bytes()
			entry, err := index.Get(ctx, key)
			if err != nil {
				return referencedChunkError(id, err)
			}
			if binary.BigEndian.Uint64(entry[:8]) != size {
				return chunkSizeError(id)
			}
			// Saturate at two distinct manifests: the ranking needs only shared/not shared.
			if entry[8] >= 2 {
				continue
			}
			entry[8]++
			if entry[8] == 2 {
				report.SharedChunks++
			}
			if err := index.Put(ctx, key, entry); err != nil {
				return fmt.Errorf("update inspection index: %w", err)
			}
		}
		return nil
	})
}

func (i *Inspector) rankObjects(ctx context.Context, index storage.ObjectStorage, report *InspectionReport) error {
	return i.walkManifests(ctx, func(id cid.CID, manifest file.FileManifest) error {
		if manifest.Size == 0 {
			return nil
		}
		chunkSizes, err := distinctChunks(ctx, manifest)
		if err != nil {
			return err
		}
		var exclusiveBytes int64
		for chunkID, size := range chunkSizes {
			entry, err := index.Get(ctx, chunkID.Bytes())
			if err != nil {
				return fmt.Errorf("read inspection index: %w", err)
			}
			if entry[8] == 1 {
				exclusiveBytes += int64(size)
			}
		}

		savedBytes := manifest.Size - exclusiveBytes
		if savedBytes <= 0 {
			return nil
		}
		report.MostDeduplicated = append(report.MostDeduplicated, ObjectDeduplication{
			Name:          manifest.Name,
			CID:           id.String(),
			Deduplication: percent(savedBytes, manifest.Size),
		})
		slices.SortStableFunc(report.MostDeduplicated, func(a, b ObjectDeduplication) int {
			return cmp.Compare(b.Deduplication, a.Deduplication)
		})
		if len(report.MostDeduplicated) > inspectionRankLimit {
			report.MostDeduplicated = report.MostDeduplicated[:inspectionRankLimit]
		}
		return nil
	})
}

func (i *Inspector) indexChunks(ctx context.Context, index storage.ObjectStorage, report *InspectionReport) error {
	var cursor *cid.CID
	for {
		ids, next, err := i.chunks.ListChunks(ctx, cursor, i.pageSize)
		if err != nil {
			return fmt.Errorf("list stored chunks: %w", err)
		}
		for _, id := range ids {
			data, err := i.chunks.Get(ctx, id)
			if err != nil {
				return fmt.Errorf("read stored chunk %s: %w", id, err)
			}
			if err := addBytes(&report.PhysicalBytes, int64(len(data))); err != nil {
				return err
			}
			report.UniqueChunks++
			// The scratch value stores the verified size followed by the sharing state.
			var entry [9]byte
			binary.BigEndian.PutUint64(entry[:8], uint64(len(data)))
			if err := index.Put(ctx, id.Bytes(), entry[:]); err != nil {
				return fmt.Errorf("write inspection index: %w", err)
			}
		}
		if next == nil {
			return ctx.Err()
		}
		cursor = next
	}
}

func (i *Inspector) Similarity(ctx context.Context, a, b string) (SimilarityReport, error) {
	objects, err := i.resolveObjects(ctx, [2]string{a, b})
	if err != nil {
		return SimilarityReport{}, err
	}
	chunksA, err := distinctChunks(ctx, objects[0].Manifest)
	if err != nil {
		return SimilarityReport{}, err
	}
	chunksB, err := distinctChunks(ctx, objects[1].Manifest)
	if err != nil {
		return SimilarityReport{}, err
	}
	report := SimilarityReport{
		FileA: objects[0].Manifest.Name,
		FileB: objects[1].Manifest.Name,
		CIDA:  objects[0].CID.String(),
		CIDB:  objects[1].CID.String(),
	}
	var unionBytes int64
	for id, size := range chunksA {
		if err := i.verifyChunk(ctx, id, size); err != nil {
			return SimilarityReport{}, err
		}
		if err := addBytes(&unionBytes, int64(size)); err != nil {
			return SimilarityReport{}, err
		}
		if sizeB, shared := chunksB[id]; shared {
			if sizeB != size {
				return SimilarityReport{}, chunkSizeError(id)
			}
			report.SharedChunks++
			report.SharedBytes += int64(size)
			delete(chunksB, id)
		}
	}
	for id, size := range chunksB {
		if err := i.verifyChunk(ctx, id, size); err != nil {
			return SimilarityReport{}, err
		}
		if err := addBytes(&unionBytes, int64(size)); err != nil {
			return SimilarityReport{}, err
		}
	}
	report.UniqueChunksA = len(chunksA) - report.SharedChunks
	report.UniqueChunksB = len(chunksB)
	report.SharedContent = 100
	if unionBytes != 0 {
		report.SharedContent = percent(report.SharedBytes, unionBytes)
	}
	return report, ctx.Err()
}

func (i *Inspector) resolveObjects(ctx context.Context, selectors [2]string) ([2]file.StoredManifest, error) {
	var objects [2]file.StoredManifest
	var byName [2]bool
	for index, selector := range selectors {
		if name, ok := strings.CutPrefix(selector, "name:"); ok {
			selectors[index] = name
			byName[index] = true
			continue
		}
		id, err := cid.ParseCID(selector)
		if err != nil {
			byName[index] = true
			continue
		}
		manifest, err := i.manifests.Get(ctx, id)
		if err != nil {
			return objects, fmt.Errorf("load object %q: %w", selector, err)
		}
		objects[index] = file.StoredManifest{CID: id, Manifest: manifest}
	}
	if byName[0] || byName[1] {
		if err := i.resolveObjectNames(ctx, selectors, byName, &objects); err != nil {
			return objects, err
		}
	}
	for index, object := range objects {
		if !object.CID.IsValid() {
			return objects, fmt.Errorf("find object named %q: %w", selectors[index], storage.ErrNotFound)
		}
	}
	return objects, nil
}

func (i *Inspector) resolveObjectNames(ctx context.Context, names [2]string, byName [2]bool, objects *[2]file.StoredManifest) error {
	return i.walkManifests(ctx, func(id cid.CID, manifest file.FileManifest) error {
		for index, name := range names {
			if !byName[index] || manifest.Name != name {
				continue
			}
			if objects[index].CID.IsValid() {
				return fmt.Errorf("%w %q; use a manifest CID", ErrAmbiguousObject, name)
			}
			objects[index] = file.StoredManifest{CID: id, Manifest: manifest}
		}
		return nil
	})
}

func (i *Inspector) walkManifests(ctx context.Context, visit func(cid.CID, file.FileManifest) error) error {
	var cursor *cid.CID
	for {
		ids, next, err := i.manifests.ListManifestCIDs(ctx, cursor, i.pageSize)
		if err != nil {
			return fmt.Errorf("list manifests: %w", err)
		}
		for _, id := range ids {
			manifest, err := i.manifests.Get(ctx, id)
			if err != nil {
				return fmt.Errorf("load manifest %s: %w", id, err)
			}
			if err := visit(id, manifest); err != nil {
				return fmt.Errorf("inspect manifest %s: %w", id, err)
			}
		}
		if next == nil {
			return ctx.Err()
		}
		cursor = next
	}
}

func distinctChunks(ctx context.Context, manifest file.FileManifest) (map[cid.CID]uint64, error) {
	refs := make(map[cid.CID]uint64)
	for _, ref := range manifest.Chunks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if size, ok := refs[ref.CID]; ok && size != ref.Size {
			return nil, chunkSizeError(ref.CID)
		}
		refs[ref.CID] = ref.Size
	}
	return refs, nil
}

func (i *Inspector) verifyChunk(ctx context.Context, id cid.CID, size uint64) error {
	data, err := i.chunks.Get(ctx, id)
	if err != nil {
		return referencedChunkError(id, err)
	}
	if uint64(len(data)) != size {
		return chunkSizeError(id)
	}
	return nil
}

func referencedChunkError(id cid.CID, err error) error {
	if errors.Is(err, storage.ErrNotFound) {
		return fmt.Errorf("%w %s: %w", ErrMissingChunk, id, err)
	}
	return fmt.Errorf("read referenced chunk %s: %w", id, err)
}

func chunkSizeError(id cid.CID) error {
	return fmt.Errorf("%w: %s", file.ErrChunkSizeMismatch, id)
}

func addBytes(total *int64, size int64) error {
	if size > math.MaxInt64-*total {
		return errors.New("inspection byte total exceeds int64")
	}
	*total += size
	return nil
}

func percent(part, total int64) float64 {
	return 100 * float64(part) / float64(total)
}
