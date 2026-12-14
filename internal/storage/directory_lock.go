package storage

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

type directoryLock struct {
	file *os.File
}

func acquireDirectoryLock(path string) (*directoryLock, error) {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("cannot acquire directory lock: %w", err)
	}
	return &directoryLock{file: file}, nil
}

func (l *directoryLock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	err := unix.Flock(int(l.file.Fd()), unix.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil
	if err != nil {
		return err
	}
	return closeErr
}
