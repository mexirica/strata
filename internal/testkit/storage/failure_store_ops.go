package storage

import (
	"context"
	"io"

	objectstorage "github.com/mexirica/strata/internal/storage"
)

func (s *FailureStore) Put(
	ctx context.Context,
	key, value []byte,
) error {
	call, err := s.before(OpPut)
	if err != nil {
		return err
	}

	err = s.inner.Put(ctx, key, value)
	return s.after(OpPut, call, err)
}

func (s *FailureStore) PutIfNotExists(
	ctx context.Context,
	key, value []byte,
) (bool, error) {
	call, err := s.before(OpPutIfNotExists)
	if err != nil {
		return false, err
	}

	inserted, err := s.inner.PutIfNotExists(ctx, key, value)
	if err = s.after(OpPutIfNotExists, call, err); err != nil {
		return false, err
	}
	return inserted, nil
}

func (s *FailureStore) Get(
	ctx context.Context,
	key []byte,
) ([]byte, error) {
	call, err := s.before(OpGet)
	if err != nil {
		return nil, err
	}

	value, err := s.inner.Get(ctx, key)
	if err = s.after(OpGet, call, err); err != nil {
		return nil, err
	}
	return value, nil
}

func (s *FailureStore) Exists(
	ctx context.Context,
	key []byte,
) (bool, error) {
	call, err := s.before(OpExists)
	if err != nil {
		return false, err
	}

	exists, err := s.inner.Exists(ctx, key)
	if err = s.after(OpExists, call, err); err != nil {
		return false, err
	}
	return exists, nil
}

func (s *FailureStore) Delete(
	ctx context.Context,
	key []byte,
) error {
	call, err := s.before(OpDelete)
	if err != nil {
		return err
	}

	err = s.inner.Delete(ctx, key)
	return s.after(OpDelete, call, err)
}

func (s *FailureStore) ListPage(
	ctx context.Context,
	prefix, after []byte,
	limit int,
) ([]objectstorage.Object, []byte, error) {
	call, err := s.before(OpListPage)
	if err != nil {
		return nil, nil, err
	}

	objects, next, err := s.inner.ListPage(ctx, prefix, after, limit)
	if err = s.after(OpListPage, call, err); err != nil {
		return nil, nil, err
	}
	return objects, next, nil
}

func (s *FailureStore) ListKeysPage(
	ctx context.Context,
	prefix, after []byte,
	limit int,
) ([][]byte, []byte, error) {
	call, err := s.before(OpListKeysPage)
	if err != nil {
		return nil, nil, err
	}

	keys, next, err := s.inner.ListKeysPage(ctx, prefix, after, limit)
	if err = s.after(OpListKeysPage, call, err); err != nil {
		return nil, nil, err
	}
	return keys, next, nil
}

func (s *FailureStore) Backup(
	ctx context.Context,
	writer io.Writer,
) error {
	call, err := s.before(OpBackup)
	if err != nil {
		return err
	}

	err = s.inner.Backup(ctx, writer)
	return s.after(OpBackup, call, err)
}

func (s *FailureStore) Restore(
	ctx context.Context,
	reader io.Reader,
) error {
	call, err := s.before(OpRestore)
	if err != nil {
		return err
	}

	err = s.inner.Restore(ctx, reader)
	return s.after(OpRestore, call, err)
}

func (s *FailureStore) Close() error {
	call, err := s.before(OpClose)
	if err != nil {
		return err
	}

	err = s.inner.Close()
	return s.after(OpClose, call, err)
}
