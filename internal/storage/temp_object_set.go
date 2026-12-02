package storage

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/dgraph-io/badger/v4"
)

type ReachabilitySet interface {
	Add(ctx context.Context, key []byte) error
	Contains(ctx context.Context, key []byte) (bool, error)
	Count(ctx context.Context) (int, error)
}

type temporaryObjectSet struct {
	db        *Badger
	directory string
	dbClosed  bool
	removed   bool
	batch     *badger.WriteBatch
}

func WithTemporaryObjectSet(fn func(ReachabilitySet) error) error {
	if fn == nil {
		return errors.New("temporary object set function is nil")
	}
	directory, err := os.MkdirTemp("", ".strata-gc-*")
	if err != nil {
		return fmt.Errorf("create temporary object set directory: %w", err)
	}
	db, err := NewBadger(directory)
	if err != nil {
		removeErr := os.RemoveAll(directory)
		err = fmt.Errorf("open temporary object set: %w", err)
		if removeErr != nil {
			err = errors.Join(err, fmt.Errorf("remove temporary object set directory: %w", removeErr))
		}
		return err
	}
	set := &temporaryObjectSet{db: db, directory: directory}
	runErr := fn(set)
	closeErr := set.close()
	return errors.Join(runErr, closeErr)
}

func (s *temporaryObjectSet) Add(ctx context.Context, key []byte) error {
	if s == nil || s.dbClosed {
		return ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.batch == nil {
		s.batch = s.db.db.NewWriteBatch()
	}
	if err := s.batch.Set(append([]byte(nil), key...), []byte{1}); err != nil {
		return err
	}
	return nil
}

func (s *temporaryObjectSet) Contains(ctx context.Context, key []byte) (bool, error) {
	if s == nil || s.dbClosed {
		return false, ErrClosed
	}
	if err := s.flushBatch(); err != nil {
		return false, err
	}
	return s.db.Exists(ctx, key)
}

func (s *temporaryObjectSet) Count(ctx context.Context) (int, error) {
	if s == nil || s.dbClosed {
		return 0, ErrClosed
	}
	if err := s.flushBatch(); err != nil {
		return 0, err
	}
	count := 0
	var cursor []byte
	for {
		keys, next, err := s.db.ListKeysPage(ctx, nil, cursor, 1000)
		if err != nil {
			return count, err
		}
		count += len(keys)
		if next == nil {
			return count, nil
		}
		cursor = next
	}
}

func (s *temporaryObjectSet) flushBatch() error {
	if s.batch == nil {
		return nil
	}
	batch := s.batch
	s.batch = nil
	if err := batch.Flush(); err != nil {
		return err
	}
	return nil
}

func (s *temporaryObjectSet) close() error {
	if s == nil || (s.dbClosed && s.removed) {
		return nil
	}
	var closeErr error
	if s.batch != nil {
		if err := s.flushBatch(); err != nil {
			closeErr = errors.Join(closeErr, fmt.Errorf("flush temporary object set: %w", err))
		}
	}
	if !s.dbClosed {
		if err := s.db.Close(); err != nil {
			closeErr = errors.Join(closeErr, fmt.Errorf("close temporary object set: %w", err))
		} else {
			s.dbClosed = true
		}
	}
	var removeErr error
	if !s.removed {
		if err := os.RemoveAll(s.directory); err != nil {
			removeErr = fmt.Errorf("remove temporary object set directory: %w", err)
		} else {
			s.removed = true
		}
	}
	return errors.Join(closeErr, removeErr)
}
