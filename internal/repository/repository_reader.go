package repository

import (
	"io"
	"sync"
)

type lockedReader struct {
	io.ReadCloser
	unlock   func()
	done     func()
	once     sync.Once
	closeErr error
}

type countingReader struct {
	reader io.Reader
	onRead func(int)
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.onRead(n)
	}
	return n, err
}

func (r *lockedReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err != nil {
		_ = r.Close()
	}
	return n, err
}

func (r *lockedReader) Close() error {
	r.once.Do(func() {
		r.closeErr = r.ReadCloser.Close()
		r.unlock()
		if r.done != nil {
			r.done()
		}
	})
	return r.closeErr
}
