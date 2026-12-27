package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mexirica/strata/internal/progress"
	"github.com/mexirica/strata/internal/repository"
	"github.com/spf13/cobra"
)

func getBackupDestination(destination string) string {
	return destination + ".backup.strata"
}

func (a *application) backupCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "backup <destination-base>",
		Short: "Create a consistent backup as <destination-base>.backup.strata",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			destination := getBackupDestination(args[0])
			var sumHex string
			err := a.runWithProgress(cmd, func(reporter progress.Reporter) error {
				var err error
				sumHex, err = a.runBackupWithProgress(cmd.Context(), destination, reporter)
				return err
			})
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return a.writeSuccess(cmd, "backup", map[string]any{"backup": destination, "sha256": sumHex})
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "backup=%s sha256=%s\n", destination, sumHex)
			return err
		},
	}
}

func (a *application) runBackup(ctx context.Context, destination string) (string, error) {
	return a.runBackupWithProgress(ctx, destination, nil)
}

func (a *application) runBackupWithProgress(ctx context.Context, destination string, reporter progress.Reporter) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	checksumPath := destination + ".sha256"
	if err := ensurePathDoesNotExist(destination, "backup destination"); err != nil {
		return "", err
	}
	if err := ensurePathDoesNotExist(checksumPath, "backup checksum file"); err != nil {
		return "", err
	}

	directory := filepath.Dir(destination)
	backupTmp, err := os.CreateTemp(directory, ".strata-backup-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create backup temporary file in %q: %w", directory, err)
	}
	backupTmpPath := backupTmp.Name()
	defer os.Remove(backupTmpPath)

	sumHex, err := a.writeBackupTempWithProgress(ctx, backupTmp, reporter)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	checksumTmpPath, err := writeChecksumTemp(directory, sumHex, filepath.Base(destination))
	if err != nil {
		return "", err
	}
	defer os.Remove(checksumTmpPath)
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if err := publishBackupFiles(backupTmpPath, destination, checksumTmpPath, checksumPath); err != nil {
		return "", err
	}
	return sumHex, nil
}

func (a *application) writeBackupTemp(ctx context.Context, backupTmp *os.File) (string, error) {
	return a.writeBackupTempWithProgress(ctx, backupTmp, nil)
}

func (a *application) writeBackupTempWithProgress(ctx context.Context, backupTmp *os.File, reporter progress.Reporter) (string, error) {
	hash := sha256.New()
	writer := io.MultiWriter(backupTmp, hash)

	if err := a.withRepository(ctx, func(n *repository.Repository) error {
		if err := n.BackupWithProgress(ctx, writer, reporter); err != nil {
			return fmt.Errorf("run backup: %w", err)
		}
		return syncAndCloseTempFile(backupTmp, "backup")
	}); err != nil {
		if closeErr := closeTempFile(backupTmp, "backup"); closeErr != nil {
			return "", errors.Join(err, closeErr)
		}
		return "", err
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}

func writeChecksumTemp(directory, sumHex, artifactName string) (string, error) {
	checksumTmp, err := os.CreateTemp(directory, ".strata-backup-sha256-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create checksum temporary file in %q: %w", directory, err)
	}
	checksumTmpPath := checksumTmp.Name()
	published := false
	defer func() {
		if !published {
			_ = closeTempFile(checksumTmp, "checksum")
			_ = os.Remove(checksumTmpPath)
		}
	}()

	if _, err := fmt.Fprintf(checksumTmp, "%s  %s\n", sumHex, artifactName); err != nil {
		return "", fmt.Errorf("write checksum temporary file %q: %w", checksumTmpPath, err)
	}
	if err := syncAndCloseTempFile(checksumTmp, "checksum"); err != nil {
		return "", err
	}

	published = true
	return checksumTmpPath, nil
}

func publishBackupFiles(backupTmpPath, destination, checksumTmpPath, checksumPath string) error {
	if err := os.Link(backupTmpPath, destination); err != nil {
		return fmt.Errorf("publish backup %q: %w", destination, err)
	}
	if err := os.Link(checksumTmpPath, checksumPath); err != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("publish checksum %q: %w", checksumPath, err)
	}
	return nil
}

func ensurePathDoesNotExist(path, label string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%w: %s %q already exists", ErrConflict, label, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %s %q: %w", label, path, err)
	}
	return nil
}

func syncAndCloseTempFile(file *os.File, label string) error {
	path := file.Name()
	syncErr := file.Sync()
	closeErr := file.Close()

	if syncErr == nil && closeErr == nil {
		return nil
	}

	var err error
	if syncErr != nil {
		err = fmt.Errorf("sync %s temporary file %q: %w", label, path, syncErr)
	}
	if closeErr != nil && !errors.Is(closeErr, os.ErrClosed) {
		closeWrapped := fmt.Errorf("close %s temporary file %q: %w", label, path, closeErr)
		if err == nil {
			err = closeWrapped
		} else {
			err = errors.Join(err, closeWrapped)
		}
	}
	return err
}

func closeTempFile(file *os.File, label string) error {
	path := file.Name()
	if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		return fmt.Errorf("close %s temporary file %q: %w", label, path, err)
	}
	return nil
}
