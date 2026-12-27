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
			var stat unix.Stat_t
			if err := unix.Fstatat(int(directory.Fd()), entry.Name(), &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return 0, 0, fmt.Errorf("stat storage file %q: %w", entry.Name(), err)
			}
			if stat.Mode&unix.S_IFMT != unix.S_IFREG {
				continue
			}
			// POSIX st_blocks counts allocated 512-byte units, including sparse files.
			if stat.Blocks < 0 || stat.Blocks > (math.MaxInt64-physical)/512 {
				return 0, 0, errors.New("storage physical byte total exceeds int64")
			}
			physical += stat.Blocks * 512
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
