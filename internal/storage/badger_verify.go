package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dgraph-io/badger/v4"
	"github.com/dgraph-io/badger/v4/options"
	"github.com/dgraph-io/badger/v4/table"
	"github.com/dgraph-io/ristretto/v2/z"
)

// verifyTables checks every block checksum of every table in Badger's manifest.
// Badger verifies data blocks neither at open nor on read by default, and a
// damaged block makes its keys, and possibly later ones, silently disappear
// from reads and compactions. It must therefore run before badger.Open, which
// starts compactions. It only reads, and costs time proportional to table size.
func verifyTables(opts badger.Options) (err error) {
	file, err := os.Open(filepath.Join(opts.Dir, badger.ManifestFilename))
	if errors.Is(err, fs.ErrNotExist) {
		return nil // a new repository, or one Badger will reject
	}
	if err != nil {
		return fmt.Errorf("open storage manifest: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close storage manifest: %w", closeErr))
		}
	}()
	manifest, _, err := badger.ReplayManifestFile(file, opts.ExternalMagicVersion, opts)
	if err != nil {
		return fmt.Errorf("read storage manifest: %w", err)
	}
	for id, entry := range manifest.Tables {
		path := table.NewFilename(id, opts.Dir)
		if err := verifyTable(path, table.Options{
			ChkMode:     options.NoVerification,
			Compression: entry.Compression,
			BlockSize:   opts.BlockSize,
		}); err != nil {
			return fmt.Errorf("verify storage table %q: %w", path, err)
		}
	}
	return nil
}

func verifyTable(path string, opts table.Options) (err error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %w", ErrCorrupted, err)
	}
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return fmt.Errorf("%w: empty table file", ErrCorrupted)
	}
	mapped, err := z.OpenMmapFile(path, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	// Close(-1) unmaps without truncating. Table.DecrRef would delete the file.
	defer func() {
		if closeErr := mapped.Close(-1); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	// Badger panics on some damaged tables instead of returning an error.
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%w: %v", ErrCorrupted, recovered)
		}
	}()
	// Badger exits the process on out-of-range footer lengths.
	if !validTableFooter(mapped.Data) {
		return fmt.Errorf("%w: invalid table footer", ErrCorrupted)
	}
	opened, err := table.OpenTable(mapped, opts)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCorrupted, err)
	}
	if err := opened.VerifyChecksum(); err != nil {
		return fmt.Errorf("%w: %w", ErrCorrupted, err)
	}
	return nil
}

// validTableFooter reports whether the lengths in the trailing
// [index][index length][checksum][checksum length] layout fit in the file.
func validTableFooter(data []byte) bool {
	const lengthSize = 4
	end := len(data) - lengthSize
	if end < 0 {
		return false
	}
	checksumLength := int(binary.BigEndian.Uint32(data[end:]))
	end -= checksumLength + lengthSize
	if end < 0 {
		return false
	}
	return int(binary.BigEndian.Uint32(data[end:])) <= end
}
