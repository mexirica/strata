package storage

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

var errDirectoryLockHeld = errors.New("storage directory lock held")

type directoryLock struct {
	file *os.File
}

func acquireDirectoryLock(path string) (*directoryLock, error) {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return nil, err
	}
	return lockExistingDirectory(path)
}

func lockExistingDirectory(path string) (*directoryLock, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("%w: %w", errDirectoryLockHeld, err)
		}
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
