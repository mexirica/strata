package storage

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestBadger_TranslateNoSpace(t *testing.T) {
	unrelated := errors.New("unrelated failure")
	tests := []struct {
		name        string
		err         error
		directory   string
		wantNoSpace bool
	}{
		{name: "raw", err: syscall.ENOSPC, directory: "/repo", wantNoSpace: true},
		{name: "nested", err: fmt.Errorf("write: %w", &os.PathError{Op: "write", Path: "/repo/data", Err: syscall.ENOSPC}), directory: "/repo", wantNoSpace: true},
		{name: "joined", err: errors.Join(unrelated, syscall.ENOSPC), directory: "/repo", wantNoSpace: true},
		{name: "without directory", err: syscall.ENOSPC, wantNoSpace: true},
		{name: "already classified", err: fmt.Errorf("%w: %w", ErrNoSpace, syscall.ENOSPC), directory: "/other", wantNoSpace: true},
		{name: "nil"},
		{name: "unrelated", err: unrelated, directory: "/repo"},
		{name: "backend discarded cause", err: errors.New("DB.Close err: no space left on device"), directory: "/repo"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := &Badger{directory: tc.directory}
			err := b.translateError(tc.err)
			if errors.Is(err, syscall.ENOSPC) != tc.wantNoSpace || errors.Is(err, ErrNoSpace) != tc.wantNoSpace {
				t.Fatalf("classification: %v", err)
			}
			if !tc.wantNoSpace || errors.Is(tc.err, ErrNoSpace) {
				if err != tc.err {
					t.Fatalf("pass-through error changed: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.err) {
				t.Fatalf("lost cause: %v", err)
			}
			if tc.directory != "" && !strings.Contains(err.Error(), fmt.Sprintf("storage directory %q", tc.directory)) {
				t.Fatalf("lost storage directory: %v", err)
			}
			if tc.directory == "" && strings.Contains(err.Error(), "directory") {
				t.Fatalf("invented storage directory: %v", err)
			}
		})
	}
}

func TestBadger_TranslateDirectoryLock(t *testing.T) {
	for _, original := range []error{
		errors.New("Cannot acquire directory lock on \"/repo\".  Another process is using this Badger database."),
		syscall.EWOULDBLOCK,
	} {
		b := &Badger{directory: "/repo"}
		err := b.translateError(original)
		if !errors.Is(err, ErrAlreadyInUse) {
			t.Fatalf("translateError returned %v, want ErrAlreadyInUse", err)
		}
		if !errors.Is(err, original) {
			t.Fatalf("translateError lost original cause: %v", err)
		}
		if !strings.Contains(err.Error(), `storage directory "/repo"`) {
			t.Fatalf("translateError lost storage directory: %v", err)
		}
	}
}
