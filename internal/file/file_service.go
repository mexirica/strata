// Package file stores and retrieves files and their manifests.
package file

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"unicode/utf8"

	"github.com/mexirica/strata/internal/content/cas"
	"github.com/mexirica/strata/internal/content/chunker"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/progress"
)

var (
	ErrInvalidConfig        = errors.New("invalid file service config")
	ErrInvalidName          = errors.New("invalid file name")
	ErrNilReader            = errors.New("reader is nil")
	ErrFileTooLarge         = errors.New("file exceeds maximum size")
	ErrTooManyChunks        = errors.New("file exceeds maximum chunk count")
	ErrChunkSizeMismatch    = errors.New("chunk size does not match reference")
	ErrManifestSizeMismatch = errors.New("manifest size does not match chunks")
)

type Config struct {
	MaxFileSize  int64
	MaxChunks    int
	MaxNameBytes int
}

type FileService struct {
	chunker       *chunker.CDC
	cas           *cas.CAS
	manifestStore *ManifestStore
	config        Config
}

func NewFileService(fileChunker *chunker.CDC, casStore *cas.CAS, manifestStore *ManifestStore, config Config) (*FileService, error) {
	if fileChunker == nil || casStore == nil || manifestStore == nil {
		return nil, fmt.Errorf("%w: dependencies must not be nil", ErrInvalidConfig)
	}
	if config.MaxFileSize <= 0 || config.MaxChunks <= 0 || config.MaxNameBytes <= 0 {
		return nil, fmt.Errorf("%w: all limits must be greater than zero", ErrInvalidConfig)
	}
	return &FileService{
		chunker:       fileChunker,
		cas:           casStore,
		manifestStore: manifestStore,
		config:        config,
	}, nil
}

// Store publishes a manifest only after every chunk is persisted. Failures may
// leave shared or orphan chunks; GC, not rollback, reclaims unreachable content.
// A manifest write that commits but reports an error can leave a complete file.
func (s *FileService) Store(
	ctx context.Context,
	name string,
	r io.Reader,
) (cid.CID, error) {
	return s.StoreWithProgress(ctx, name, r, nil)
}

// StoreWithProgress reports cumulative bytes and successfully stored chunks.
func (s *FileService) StoreWithProgress(
	ctx context.Context,
	name string,
	r io.Reader,
	report progress.Reporter,
) (cid.CID, error) {
	if ctx == nil {
		return cid.CID{}, errors.New("context is nil")
	}
	if r == nil {
		return cid.CID{}, ErrNilReader
	}
	if len(name) == 0 || len(name) > s.config.MaxNameBytes || !utf8.ValidString(name) {
		return cid.CID{}, ErrInvalidName
	}

	var (
		chunks []ChunkReference
		size   int64
	)
	if err := ctx.Err(); err != nil {
		return cid.CID{}, err
	}
	if report != nil {
		if err := report(progress.Event{Operation: "add", Phase: "chunking"}); err != nil {
			return cid.CID{}, err
		}
	}
	err := s.chunker.Split(ctx, r, func(chunk []byte) error {
		if len(chunks) == s.config.MaxChunks {
			return ErrTooManyChunks
		}
		if int64(len(chunk)) > s.config.MaxFileSize-size {
			return ErrFileTooLarge
		}
		chunkCID, err := s.cas.Put(ctx, chunk)
		if err != nil {
			return err
		}

		chunks = append(chunks, ChunkReference{CID: chunkCID, Size: uint64(len(chunk))})
		size += int64(len(chunk))

		if report != nil {
			if err := report(progress.Event{
				Operation: "add", Phase: "chunking", BytesProcessed: size,
				ChunksProcessed: int64(len(chunks)),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return cid.CID{}, err
	}

	manifestCID, err := s.manifestStore.Put(ctx, FileManifest{
		Version: CurrentVersion,
		Name:    name,
		Size:    size,
		Chunks:  chunks,
	})
	if err != nil {
		return cid.CID{}, err
	}
	if report != nil {
		if err := report(progress.Event{
			Operation: "add", Phase: "manifest", BytesProcessed: size,
			ChunksProcessed: int64(len(chunks)), ManifestsProcessed: 1,
		}); err != nil {
			return cid.CID{}, err
		}
	}
	return manifestCID, nil
}

// Retrieve verifies the manifest before returning a stream. Chunk integrity and
// length errors surface during Read; Close cancels the producer even after EOF.
func (s *FileService) Retrieve(
	ctx context.Context,
	manifestCID cid.CID,
) (io.ReadCloser, *FileManifest, error) {
	return s.RetrieveWithProgress(ctx, manifestCID, nil)
}

// RetrieveWithProgress reports bytes and verified chunks delivered to the stream.
func (s *FileService) RetrieveWithProgress(
	ctx context.Context,
	manifestCID cid.CID,
	report progress.Reporter,
) (io.ReadCloser, *FileManifest, error) {
	if ctx == nil {
		return nil, nil, errors.New("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	manifest, err := s.manifestStore.Get(ctx, manifestCID)
	if err != nil {
		return nil, nil, err
	}
	if report != nil {
		if err := report(progress.Event{
			Operation: "get", Phase: "stream", TotalBytes: manifest.Size,
		}); err != nil {
			return nil, nil, err
		}
	}

	streamCtx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	done := make(chan struct{})
	reader := &retrievalReader{
		PipeReader: pr,
		cancel:     cancel,
		done:       done,
	}

	go func() {
		defer close(done)
		defer reader.cancelProducer()
		_ = pw.CloseWithError(s.writeChunks(streamCtx, pw, manifest, report))
	}()

	return reader, &manifest, nil
}

// writeChunks emits only verified chunks whose individual and cumulative sizes
// match the manifest. A later failure leaves the already verified prefix intact.
func (s *FileService) writeChunks(ctx context.Context, writer *io.PipeWriter, manifest FileManifest, report progress.Reporter) error {
	var written, chunksProcessed int64
	for _, chunkRef := range manifest.Chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk, err := s.cas.Get(ctx, chunkRef.CID)
		if err != nil {
			return err
		}
		if uint64(len(chunk)) != chunkRef.Size {
			return ErrChunkSizeMismatch
		}
		if int64(len(chunk)) > manifest.Size-written {
			return ErrManifestSizeMismatch
		}
		if _, err := writer.Write(chunk); err != nil {
			return err
		}
		written += int64(len(chunk))
		chunksProcessed++
		if report != nil {
			if err := report(progress.Event{
				Operation: "get", Phase: "stream", BytesProcessed: written,
				ChunksProcessed: chunksProcessed, TotalBytes: manifest.Size,
			}); err != nil {
				return err
			}
		}
	}
	if written != manifest.Size {
		return ErrManifestSizeMismatch
	}
	return nil
}

func (s *FileService) Delete(ctx context.Context, manifestCID cid.CID) error {
	if ctx == nil {
		return errors.New("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.manifestStore.Delete(ctx, manifestCID)
}

func (s *FileService) List(ctx context.Context, after *cid.CID, limit int) ([]StoredManifest, *cid.CID, error) {
	if ctx == nil {
		return nil, nil, errors.New("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return s.manifestStore.ListManifests(ctx, after, limit)
}

type retrievalReader struct {
	*io.PipeReader
	cancel     context.CancelFunc
	cancelOnce sync.Once
	closeOnce  sync.Once
	closeErr   error
	done       chan struct{}
}

func (r *retrievalReader) Read(p []byte) (int, error) {
	n, err := r.PipeReader.Read(p)
	if err != nil {
		_ = r.Close()
	}
	return n, err
}

func (r *retrievalReader) Close() error {
	r.closeOnce.Do(func() {
		r.cancelProducer()
		r.closeErr = r.PipeReader.Close()
		<-r.done
	})
	return r.closeErr
}

func (r *retrievalReader) cancelProducer() {
	r.cancelOnce.Do(r.cancel)
}
