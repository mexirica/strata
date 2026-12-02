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

	measureHeap := func(cardinality int) (uint64, error) {
		runtime.GC()
		var before runtime.MemStats
		runtime.ReadMemStats(&before)
		var during uint64
		err := storage.WithTemporaryObjectSet(func(set storage.ReachabilitySet) error {
			key := make([]byte, 34)
			for index := 0; index < cardinality; index++ {
				binary.BigEndian.PutUint64(key[26:], uint64(index))
				if err := set.Add(ctx, key); err != nil {
					return err
				}
			}
			runtime.GC()
			var snapshot runtime.MemStats
			runtime.ReadMemStats(&snapshot)
			if snapshot.HeapAlloc > before.HeapAlloc {
				during = snapshot.HeapAlloc - before.HeapAlloc
			}
			runtime.KeepAlive(set)
			return nil
		})
		return during, err
	}

	small, err := measureHeap(1000)
	if err != nil {
		t.Fatalf("measure small set heap: %v", err)
	}
	large, err := measureHeap(100000)
	if err != nil {
		t.Fatalf("measure large set heap: %v", err)
	}
	const extraLimit = 64 << 20
	if large > small+extraLimit {
		t.Fatalf("heap growth between 1k and 100k keys is %d bytes, limit %d bytes (small=%d, large=%d)", large-small, extraLimit, small, large)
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
