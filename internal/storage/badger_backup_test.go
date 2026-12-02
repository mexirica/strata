package storage

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestBadger_BackupRoundTripIncludesStoredKeys(t *testing.T) {
	source, err := NewBadger(filepath.Join(t.TempDir(), "source"))
	if err != nil {
		t.Fatalf("open source storage: %v", err)
	}
	t.Cleanup(func() { _ = source.Close() })

	ctx := context.Background()
	entries := map[string][]byte{
		"repository:metadata": []byte(`{"format_version":1}`),
		"chunk:alpha":         []byte("chunk bytes"),
		"manifest:beta":       []byte("manifest bytes"),
	}
	for key, value := range entries {
		if err := source.Put(ctx, []byte(key), value); err != nil {
			t.Fatalf("seed %q: %v", key, err)
		}
	}

	var backup bytes.Buffer
	if err := source.Backup(ctx, &backup); err != nil {
		t.Fatalf("backup: %v", err)
	}

	destination, err := NewBadger(filepath.Join(t.TempDir(), "destination"))
	if err != nil {
		t.Fatalf("open destination storage: %v", err)
	}
	t.Cleanup(func() { _ = destination.Close() })

	if err := destination.db.Load(bytes.NewReader(backup.Bytes()), 16); err != nil {
		t.Fatalf("load backup: %v", err)
	}

	for key, want := range entries {
		got, err := destination.Get(ctx, []byte(key))
		if err != nil {
			t.Fatalf("get %q after load: %v", key, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("value mismatch for %q: got %q want %q", key, got, want)
		}
	}
}

func TestBadger_RestoreRoundTripIncludesStoredKeys(t *testing.T) {
	ctx := context.Background()
	source, err := NewBadger(filepath.Join(t.TempDir(), "source"))
	if err != nil {
		t.Fatalf("open source storage: %v", err)
	}
	t.Cleanup(func() { _ = source.Close() })

	entries := map[string][]byte{
		"repository:metadata": []byte(`{"format_version":1}`),
		"chunk:alpha":         []byte("chunk bytes"),
		"manifest:beta":       []byte("manifest bytes"),
	}
	for key, value := range entries {
		if err := source.Put(ctx, []byte(key), value); err != nil {
			t.Fatalf("seed %q: %v", key, err)
		}
	}
	var backup bytes.Buffer
	if err := source.Backup(ctx, &backup); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if err := source.Close(); err != nil {
		t.Fatalf("close source: %v", err)
	}

	destination, err := NewBadger(filepath.Join(t.TempDir(), "destination"))
	if err != nil {
		t.Fatalf("open destination storage: %v", err)
	}
	t.Cleanup(func() { _ = destination.Close() })
	if err := destination.Restore(ctx, bytes.NewReader(backup.Bytes())); err != nil {
		t.Fatalf("restore: %v", err)
	}
	for key, want := range entries {
		got, err := destination.Get(ctx, []byte(key))
		if err != nil {
			t.Fatalf("get %q after restore: %v", key, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("value mismatch for %q: got %q want %q", key, got, want)
		}
	}
}

func TestBadger_BackupHonorsCancellationDuringWrite(t *testing.T) {
	store, err := NewBadger(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	if err := store.Put(ctx, []byte("repository:metadata"), []byte(`{"format_version":1}`)); err != nil {
		t.Fatalf("seed metadata: %v", err)
	}
	if err := store.Put(ctx, []byte("chunk:alpha"), bytes.Repeat([]byte("x"), 1<<20)); err != nil {
		t.Fatalf("seed chunk: %v", err)
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	writer := &cancelingWriter{cancel: cancel}
	err = store.Backup(cancelCtx, writer)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("backup returned %v, want context.Canceled", err)
	}
}

type cancelingWriter struct {
	cancel func()
	wrote  bool
}

func (w *cancelingWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
		w.cancel()
	}
	return len(p), nil
}
