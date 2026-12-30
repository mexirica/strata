package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mexirica/strata/internal/repository"
	"github.com/spf13/cobra"
)

func (a *application) restoreCommand() *cobra.Command {
	var force bool
	command := &cobra.Command{
		Use:   "restore <backup> <data-dir>",
		Short: "Restore a validated backup into a data directory",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := a.runRestore(cmd.Context(), cmd.InOrStdin(), cmd.ErrOrStderr(), args[0], args[1], force)
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return a.writeSuccess(cmd, "restore", map[string]any{"destination": filepath.Clean(args[1])})
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "restored=%s\n", filepath.Clean(args[1]))
			return err
		},
	}
	command.Flags().BoolVar(&force, "force", false, "replace a non-empty destination after explicit confirmation")
	return command
}

func (a *application) runRestore(ctx context.Context, input io.Reader, output io.Writer, backupPath, dataDir string, force bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	backupPath = filepath.Clean(backupPath)
	dataDir = filepath.Clean(dataDir)

	info, err := os.Stat(backupPath)
	if err != nil {
		return fmt.Errorf("inspect backup %q: %w", backupPath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("backup %q is not a regular file", backupPath)
	}

	destination, err := inspectRestoreDestination(dataDir)
	if err != nil {
		return err
	}
	replaceAuthorized := force
	if destination.nonEmpty && !replaceAuthorized {
		if a.jsonOutput {
			return &classifiedError{
				err:      fmt.Errorf("%w: restore destination %q is non-empty; confirmation required", ErrConflict, dataDir),
				category: CategoryConflict,
				details:  map[string]any{"confirmation_required": true, "destination": dataDir},
			}
		}
		confirmed, confirmationErr := confirmRestore(input, output)
		if confirmationErr != nil {
			return confirmationErr
		}
		if !confirmed {
			return &classifiedError{err: errors.New("restore cancelled"), category: CategoryCancellation}
		}
		replaceAuthorized = true
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	backup, err := os.Open(backupPath)
	if err != nil {
		return fmt.Errorf("open backup %q: %w", backupPath, err)
	}
	defer backup.Close()

	expected, err := readBackupChecksum(backupPath)
	if err != nil {
		return err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, backup); err != nil {
		return fmt.Errorf("checksum backup %q: %w", backupPath, err)
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != expected {
		return fmt.Errorf("%w: backup checksum mismatch: file=%s calculated=%s", ErrCorruption, expected, actual)
	}
	if _, err := backup.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind backup %q: %w", backupPath, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	parent := filepath.Dir(dataDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create restore parent directory %q: %w", parent, err)
	}
	tempDir, err := os.MkdirTemp(parent, ".strata-restore-*")
	if err != nil {
		return fmt.Errorf("create temporary restore directory in %q: %w", parent, err)
	}
	defer os.RemoveAll(tempDir)

	repoConfig, err := a.restoreRepositoryConfig(dataDir)
	if err != nil {
		return err
	}
	repoConfig.DataDir = tempDir
	repoConfig.StorageWarning = a.recordStorageWarning
	if err := repository.RestoreAndValidate(ctx, repoConfig, backup); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := publishRestore(tempDir, dataDir, replaceAuthorized); err != nil {
		return err
	}
	return nil
}

func readBackupChecksum(backupPath string) (string, error) {
	checksumPath := backupPath + ".sha256"
	data, err := os.ReadFile(checksumPath)
	if err != nil {
		return "", fmt.Errorf("read backup checksum %q: %w", checksumPath, err)
	}
	line := strings.TrimRight(string(data), "\r\n")
	if strings.Contains(line, "\n") {
		return "", fmt.Errorf("%w: invalid backup checksum format in %q", ErrInvalidInput, checksumPath)
	}
	parts := strings.SplitN(line, "  ", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("%w: invalid backup checksum format in %q", ErrInvalidInput, checksumPath)
	}
	sum, err := hex.DecodeString(parts[0])
	if err != nil || len(sum) != sha256.Size {
		return "", fmt.Errorf("%w: invalid SHA-256 checksum in %q", ErrInvalidInput, checksumPath)
	}
	if parts[1] != filepath.Base(backupPath) {
		return "", fmt.Errorf("%w: backup checksum name mismatch in %q", ErrInvalidInput, checksumPath)
	}
	return hex.EncodeToString(sum), nil
}

func (a *application) restoreRepositoryConfig(dataDir string) (repository.Config, error) {
	cfg := defaultConfig()
	if _, err := os.Stat(a.configPath); err == nil {
		var loadErr error
		cfg, loadErr = loadConfig(a.configPath)
		if loadErr != nil {
			return repository.Config{}, fmt.Errorf("read restore configuration %q: %w", a.configPath, loadErr)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return repository.Config{}, fmt.Errorf("inspect restore configuration %q: %w", a.configPath, err)
	}
	repoConfig, err := cfg.repositoryConfig()
	if err != nil {
		return repository.Config{}, err
	}
	repoConfig.DataDir = dataDir
	return repoConfig, nil
}

type restoreDestination struct {
	exists   bool
	nonEmpty bool
}

func inspectRestoreDestination(dataDir string) (restoreDestination, error) {
	info, err := os.Lstat(dataDir)
	if err == nil {
		if !info.IsDir() {
			return restoreDestination{}, fmt.Errorf("%w: restore destination %q is not a directory", ErrConflict, dataDir)
		}
		entries, err := os.ReadDir(dataDir)
		if err != nil {
			return restoreDestination{}, fmt.Errorf("inspect restore destination %q: %w", dataDir, err)
		}
		return restoreDestination{exists: true, nonEmpty: len(entries) > 0}, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return restoreDestination{}, nil
	}
	return restoreDestination{}, fmt.Errorf("inspect restore destination %q: %w", dataDir, err)
}

func confirmRestore(input io.Reader, output io.Writer) (bool, error) {
	fmt.Fprint(output, "Restore destination is non-empty. Replace it? [y/N] ")
	reader := bufio.NewReader(input)
	answer, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read restore confirmation: %w", err)
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

func publishRestore(tempDir, dataDir string, replaceAuthorized bool) error {
	destination, err := inspectRestoreDestination(dataDir)
	if err != nil {
		return err
	}
	if !destination.exists {
		if err := os.Rename(tempDir, dataDir); err != nil {
			return fmt.Errorf("publish restored repository %q: %w", dataDir, err)
		}
		return nil
	}

	if !replaceAuthorized {
		if destination.nonEmpty {
			return fmt.Errorf("%w: restore destination %q became non-empty during restore; rerun with --force or confirm replacement", ErrConflict, dataDir)
		}
		if err := os.Remove(dataDir); err != nil {
			return fmt.Errorf("prepare empty restore destination %q: %w", dataDir, err)
		}
		if err := os.Rename(tempDir, dataDir); err != nil {
			return fmt.Errorf("publish restored repository %q: %w", dataDir, err)
		}
		return nil
	}

	oldTemp, err := os.CreateTemp(filepath.Dir(dataDir), ".strata-restore-old-*")
	if err != nil {
		return fmt.Errorf("reserve rollback path for restore destination %q: %w", dataDir, err)
	}
	oldPath := oldTemp.Name()
	if err := oldTemp.Close(); err != nil {
		_ = os.Remove(oldPath)
		return fmt.Errorf("close rollback path for restore destination %q: %w", dataDir, err)
	}
	if err := os.Remove(oldPath); err != nil {
		return fmt.Errorf("prepare rollback path for restore destination %q: %w", dataDir, err)
	}
	if err := os.Rename(dataDir, oldPath); err != nil {
		return fmt.Errorf("preserve existing restore destination %q: %w", dataDir, err)
	}
	if err := os.Rename(tempDir, dataDir); err != nil {
		if rollbackErr := os.Rename(oldPath, dataDir); rollbackErr != nil {
			return errors.Join(
				fmt.Errorf("publish restored repository %q: %w", dataDir, err),
				fmt.Errorf("restore previous destination %q: %w", dataDir, rollbackErr),
			)
		}
		return fmt.Errorf("publish restored repository %q: %w", dataDir, err)
	}
	if err := os.RemoveAll(oldPath); err != nil {
		return fmt.Errorf("remove previous restore destination %q: %w", oldPath, err)
	}
	return nil
}
