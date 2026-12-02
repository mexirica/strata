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
	"github.com/mexirica/strata/internal/storage"
	"github.com/spf13/cobra"
)

func (a *application) restoreCommand() *cobra.Command {
	var force bool
	command := &cobra.Command{
		Use:   "restore <backup> <data-dir>",
		Short: "Restore a validated backup into a data directory",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := a.runRestore(cmd.Context(), cmd.InOrStdin(), cmd.ErrOrStderr(), args[0], args[1], force)
			if err != nil {
				return err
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

	if err := checkRestoreDestination(dataDir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dataDir)
	switch {
	case err == nil && len(entries) > 0 && !force:
		confirmed, confirmationErr := confirmRestore(input, output)
		if confirmationErr != nil {
			return confirmationErr
		}
		if !confirmed {
			return errors.New("restore cancelled")
		}
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("inspect restore destination %q: %w", dataDir, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	backup, err := os.Open(backupPath)
	if err != nil {
		return fmt.Errorf("open backup %q: %w", backupPath, err)
	}
	defer backup.Close()

	expected, err := readBackupChecksum(backupPath + ".sha256")
	if err != nil {
		return err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, backup); err != nil {
		return fmt.Errorf("checksum backup %q: %w", backupPath, err)
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != expected {
		return fmt.Errorf("backup checksum mismatch: file=%s calculated=%s", expected, actual)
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

	db, err := storage.NewBadger(tempDir)
	if err != nil {
		return fmt.Errorf("open temporary restore storage %q: %w", tempDir, err)
	}
	if err := db.Restore(ctx, backup); err != nil {
		closeErr := db.Close()
		if closeErr != nil {
			return errors.Join(fmt.Errorf("load backup into temporary repository: %w", err),
				fmt.Errorf("close temporary restore storage: %w", closeErr))
		}
		return fmt.Errorf("load backup into temporary repository: %w", err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close temporary restore storage: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	repoConfig, err := a.restoreRepositoryConfig(dataDir)
	if err != nil {
		return err
	}
	repoConfig.DataDir = tempDir
	repo, err := repository.Open(ctx, repoConfig)
	if err != nil {
		return fmt.Errorf("open restored repository: %w", err)
	}
	issues, scrubErr := repo.Scrub(ctx)
	closeErr := a.closeRepository(repo)
	if scrubErr != nil {
		if closeErr != nil {
			return errors.Join(fmt.Errorf("scrub restored repository: %w", scrubErr),
				fmt.Errorf("close restored repository: %w", closeErr))
		}
		return fmt.Errorf("scrub restored repository: %w", scrubErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close restored repository: %w", closeErr)
	}
	if len(issues) > 0 {
		return fmt.Errorf("restored repository integrity check found %d issue(s): %s",
			len(issues), formatScrubIssue(issues[0]))
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := publishRestore(tempDir, dataDir); err != nil {
		return err
	}
	return nil
}

func readBackupChecksum(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read backup checksum %q: %w", path, err)
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return "", fmt.Errorf("invalid backup checksum format in %q", path)
	}
	sum, err := hex.DecodeString(fields[0])
	if err != nil || len(sum) != sha256.Size {
		return "", fmt.Errorf("invalid SHA-256 checksum in %q", path)
	}
	if fields[1] != filepath.Base(path[:len(path)-len(".sha256")]) {
		return "", fmt.Errorf("backup checksum name mismatch in %q", path)
	}
	return hex.EncodeToString(sum), nil
}

func checkRestoreDestination(dataDir string) error {
	info, err := os.Lstat(dataDir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("restore destination %q is not a directory", dataDir)
		}
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("inspect restore destination %q: %w", dataDir, err)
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

func publishRestore(tempDir, dataDir string) error {
	info, err := os.Lstat(dataDir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("restore destination %q is not a directory", dataDir)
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
				return errors.Join(fmt.Errorf("publish restored repository %q: %w", dataDir, err),
					fmt.Errorf("restore previous destination %q: %w", dataDir, rollbackErr))
			}
			return fmt.Errorf("publish restored repository %q: %w", dataDir, err)
		}
		if err := os.RemoveAll(oldPath); err != nil {
			return fmt.Errorf("remove previous restore destination %q: %w", oldPath, err)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect restore destination %q: %w", dataDir, err)
	}
	if err := os.Rename(tempDir, dataDir); err != nil {
		return fmt.Errorf("publish restored repository %q: %w", dataDir, err)
	}
	return nil
}
