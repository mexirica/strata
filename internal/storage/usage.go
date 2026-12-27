package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"

	"golang.org/x/sys/unix"
)

// Usage reports allocated regular-file bytes in Badger's flat data directory and bytes
// available to the current user on its filesystem, not live content sizes.
func (b *Badger) Usage(ctx context.Context) (physical, available int64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	directory, err := os.Open(b.directory)
	if err != nil {
		return 0, 0, fmt.Errorf("open storage directory for usage: %w", err)
	}
	defer func() { err = errors.Join(err, directory.Close()) }()
	for {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		entries, readErr := directory.ReadDir(100)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return 0, 0, fmt.Errorf("read storage directory for usage: %w", readErr)
		}
		for _, entry := range entries {
			allocated, regular, err := allocatedRegularFileBytes(int(directory.Fd()), entry.Name())
			if err != nil {
				return 0, 0, err
			}
			if !regular {
				continue
			}
			if allocated > math.MaxInt64-physical {
				return 0, 0, errors.New("storage physical byte total exceeds int64")
			}
			physical += allocated
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(directory.Fd()), &stat); err != nil {
		return 0, 0, fmt.Errorf("stat storage filesystem: %w", err)
	}
	if stat.Bsize <= 0 || stat.Bavail > uint64(math.MaxInt64)/uint64(stat.Bsize) {
		return 0, 0, errors.New("storage available byte total exceeds int64")
	}
	return physical, int64(stat.Bavail * uint64(stat.Bsize)), ctx.Err()
}

func allocatedRegularFileBytes(directoryFD int, name string) (int64, bool, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(directoryFD, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("stat storage file %q: %w", name, err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return 0, false, nil
	}
	// POSIX st_blocks counts allocated 512-byte units, including sparse files.
	if stat.Blocks < 0 || stat.Blocks > math.MaxInt64/512 {
		return 0, false, errors.New("storage file allocated bytes exceed int64")
	}
	return stat.Blocks * 512, true, nil
}
