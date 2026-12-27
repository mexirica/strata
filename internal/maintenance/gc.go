// Package maintenance provides garbage collection and integrity checking for stored files.
package maintenance

import (
	"context"
	"errors"
	"fmt"

	"github.com/mexirica/strata/internal/content/cas"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/file"
	"github.com/mexirica/strata/internal/progress"
	"github.com/mexirica/strata/internal/storage"
)

var ErrInvalidConfig = errors.New("invalid maintenance config")

type GCReport struct {
	ManifestsScanned int
	ChunksReferenced int
	ChunksScanned    int
	ChunksDeleted    int
}

type GarbageCollector struct {
	cas           *cas.CAS
	manifestStore *file.ManifestStore
	pageSize      int
}

func NewGarbageCollector(casStore *cas.CAS, manifestStore *file.ManifestStore, pageSize int) (*GarbageCollector, error) {
	if casStore == nil || manifestStore == nil || pageSize <= 0 {
		return nil, fmt.Errorf("%w: dependencies must not be nil and page size must be greater than zero", ErrInvalidConfig)
	}
	return &GarbageCollector{cas: casStore, manifestStore: manifestStore, pageSize: pageSize}, nil
}

// Run completes verified marking before deleting anything. Reachability is held
// in a temporary disk-backed set; callers must exclude concurrent mutations.
// On failure, the report retains completed work. In dry-run, ChunksDeleted
// counts deletion candidates.
func (g *GarbageCollector) Run(ctx context.Context, dryRun bool) (report GCReport, err error) {
	return g.RunWithProgress(ctx, dryRun, nil)
}

// RunWithProgress reports verified marking and physical-chunk sweep progress.
func (g *GarbageCollector) RunWithProgress(ctx context.Context, dryRun bool, reporter progress.Reporter) (report GCReport, err error) {
	if ctx == nil {
		return report, errors.New("context is nil")
	}
	if reporter != nil {
		if err := reporter(progress.Event{Operation: "gc", Phase: "mark"}); err != nil {
			return report, err
		}
	}

	err = storage.WithTemporaryObjectSet(func(referenced storage.ReachabilitySet) error {
		if err := g.mark(ctx, referenced, &report, reporter); err != nil {
			return err
		}
		count, err := referenced.Count(ctx)
		if err != nil {
			return err
		}
		report.ChunksReferenced = count
		return g.sweep(ctx, referenced, dryRun, &report, reporter)
	})
	return report, err
}

func (g *GarbageCollector) mark(ctx context.Context, referenced storage.ReachabilitySet, report *GCReport, reporter progress.Reporter) error {
	var manifestCursor *cid.CID
	for {
		manifests, next, err := g.manifestStore.ListManifests(ctx, manifestCursor, g.pageSize)
		if err != nil {
			return err
		}
		for _, stored := range manifests {
			report.ManifestsScanned++
			for _, chunkReference := range stored.Manifest.Chunks {
				if err := referenced.Add(ctx, chunkReference.CID.Bytes()); err != nil {
					return err
				}
			}
			if reporter != nil {
				if err := reporter(progress.Event{
					Operation: "gc", Phase: "mark", ManifestsProcessed: int64(report.ManifestsScanned),
				}); err != nil {
					return err
				}
			}
		}
		if next == nil {
			break
		}
		manifestCursor = next
	}
	return nil
}

func (g *GarbageCollector) sweep(ctx context.Context, referenced storage.ReachabilitySet, dryRun bool, report *GCReport, reporter progress.Reporter) error {
	var chunkCursor *cid.CID
	for {
		chunks, next, err := g.cas.ListChunks(ctx, chunkCursor, g.pageSize)
		if err != nil {
			return err
		}
		for _, chunkCID := range chunks {
			report.ChunksScanned++
			reachable, err := referenced.Contains(ctx, chunkCID.Bytes())
			if err != nil {
				return err
			}
			if !reachable {
				if !dryRun {
					if err := g.cas.Delete(ctx, chunkCID); err != nil {
						return err
					}
				}
				report.ChunksDeleted++
			}
			if reporter != nil {
				if err := reporter(progress.Event{
					Operation: "gc", Phase: "sweep", ChunksProcessed: int64(report.ChunksScanned),
					ManifestsProcessed: int64(report.ManifestsScanned),
				}); err != nil {
					return err
				}
			}
		}
		if next == nil {
			break
		}
		chunkCursor = next
	}
	return nil
}
