package storage

import (
	"context"
	"io"
)

type contextWriter struct {
	ctx context.Context
	w   io.Writer
}

func (cw *contextWriter) Write(p []byte) (int, error) {
	if err := cw.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := cw.w.Write(p)
	if err != nil {
		return n, err
	}
	if err := cw.ctx.Err(); err != nil {
		return n, err
	}
	return n, nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
	// check, if set, can fail a read for reasons other than cancellation.
	check func() error
}

func (cr *contextReader) Read(p []byte) (int, error) {
	if err := cr.ctx.Err(); err != nil {
		return 0, err
	}
	if cr.check != nil {
		if err := cr.check(); err != nil {
			return 0, err
		}
	}
	n, err := cr.r.Read(p)
	if err != nil {
		return n, err
	}
	if err := cr.ctx.Err(); err != nil {
		return n, err
	}
	return n, nil
}
