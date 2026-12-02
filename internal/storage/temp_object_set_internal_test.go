package storage

import (
	"os"
	"testing"
)

func TestTemporaryObjectSetCloseIsRepeatable(t *testing.T) {
	directory, err := os.MkdirTemp("", ".strata-gc-close-test-*")
	if err != nil {
		t.Fatalf("create temporary directory: %v", err)
	}
	db, err := NewBadger(directory)
	if err != nil {
		t.Fatalf("open temporary Badger: %v", err)
	}
	set := &temporaryObjectSet{db: db, directory: directory}

	if err := set.close(); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := set.close(); err != nil {
		t.Fatalf("repeat close: %v", err)
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("temporary directory remains: %v", err)
	}
}
