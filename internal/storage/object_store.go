// Package storage defines and implements persistent object storage.
package storage

import (
	"context"
	"errors"
	"io"
)

var (
	ErrNotFound        = errors.New("object not found")
	ErrClosed          = errors.New("object storage closed")
	ErrContentMismatch = errors.New("stored object content mismatch")
	ErrNoSpace         = errors.New("no space left on device")
	ErrAlreadyInUse    = errors.New("storage is already in use")
	// ErrCorrupted reports damaged storage files; storage refuses to open.
	ErrCorrupted = errors.New("corrupted storage")
	// ErrWriteFailed reports a failed sync, write, or memtable flush. It is
	// permanent for the storage instance: later writes and Close return it.
	ErrWriteFailed = errors.New("storage write failed")
	// ErrFlushStalled reports a close abandoned because flushing keeps failing.
	ErrFlushStalled = errors.New("storage close abandoned while memtable flush keeps failing")
	// ErrReclaimIncomplete reports a compaction failure during reclamation.
	// Stored keys and values are unaffected.
	ErrReclaimIncomplete = errors.New("disk space reclamation incomplete")
)

type ObjectStorage interface {
	Put(ctx context.Context, key, value []byte) error
	PutIfNotExists(ctx context.Context, key, value []byte) (inserted bool, err error)
	Get(ctx context.Context, key []byte) ([]byte, error)
	Exists(ctx context.Context, key []byte) (bool, error)
	Delete(ctx context.Context, key []byte) error
	ListPage(ctx context.Context, prefix, after []byte, limit int) ([]Object, []byte, error)
	ListKeysPage(ctx context.Context, prefix, after []byte, limit int) ([][]byte, []byte, error)
	Backup(ctx context.Context, w io.Writer) error
	Restore(ctx context.Context, r io.Reader) error
	Close() error
}

type Object struct {
	Key   []byte
	Value []byte
}
