package storage_test

import (
	"context"
	"encoding/binary"
	"os"
	"runtime"
	"testing"

	"github.com/mexirica/strata/internal/storage"
)

func TestTemporaryObjectSetUniqueAndCleanup(t *testing.T) {
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	ctx := context.Background()

	err := storage.WithTemporaryObjectSet(func(set storage.ReachabilitySet) error {
		for _, key := range [][]byte{[]byte("one"), []byte("one"), []byte("two")} {
			if err := set.Add(ctx, key); err != nil {
				return err
			}
		}
		for _, key := range []struct {
			key  []byte
			want bool
		}{
			{key: []byte("one"), want: true},
			{key: []byte("two"), want: true},
			{key: []byte("missing"), want: false},
		} {
			got, err := set.Contains(ctx, key.key)
			if err != nil {
				return err
			}
			if got != key.want {
				t.Fatalf("Contains(%q) = %t, want %t", key.key, got, key.want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("use temporary object set: %v", err)
	}
	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatalf("read temporary root: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary object set left %d entries behind", len(entries))
	}
}

func TestTemporaryObjectSetHighCardinalityHeapBound(t *testing.T) {
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	ctx := context.Background()

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	const cardinality = 100000
	err := storage.WithTemporaryObjectSet(func(set storage.ReachabilitySet) error {
		key := make([]byte, 34)
		for index := 0; index < cardinality; index++ {
			binary.BigEndian.PutUint64(key[26:], uint64(index))
			if err := set.Add(ctx, key); err != nil {
				return err
			}
		}
		key[26] = 0
		return nil
	})
	if err != nil {
		t.Fatalf("use high-cardinality temporary object set: %v", err)
	}

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	const heapLimit = 64 << 20
	if after.HeapAlloc > before.HeapAlloc+heapLimit {
		t.Fatalf("heap grew by %d bytes, limit %d bytes", after.HeapAlloc-before.HeapAlloc, heapLimit)
	}
}

func BenchmarkTemporaryObjectSet(b *testing.B) {
	const cardinality = 100000
	ctx := context.Background()
	for index := 0; index < b.N; index++ {
		err := storage.WithTemporaryObjectSet(func(set storage.ReachabilitySet) error {
			key := make([]byte, 34)
			for item := 0; item < cardinality; item++ {
				binary.BigEndian.PutUint64(key[26:], uint64(item))
				if err := set.Add(ctx, key); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}
