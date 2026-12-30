package repository

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/mexirica/strata/internal/maintenance"
	"github.com/mexirica/strata/internal/storage"
)

// RestoreIntegrityError reports integrity failures found by the post-restore scrub.
type RestoreIntegrityError struct {
	Issues []maintenance.ScrubIssue
}

func (e *RestoreIntegrityError) Error() string {
	if e == nil || len(e.Issues) == 0 {
		return "restored repository integrity check found issues"
	}
	return fmt.Sprintf("restored repository integrity check found %d issue(s): %s", len(e.Issues), e.Issues[0].String())
}

func (e *RestoreIntegrityError) Unwrap() error {
	if e == nil || len(e.Issues) == 0 {
		return nil
	}
	return e.Issues[0].Err
}

// RestoreAndValidate loads a backup stream into config.DataDir, then reopens and
// scrubs the restored repository before reporting success.
func RestoreAndValidate(ctx context.Context, config Config, backup io.Reader) error {
	config = applyDefaults(config)
	if backup == nil {
		return errors.New("backup reader is nil")
	}
	if err := validateConfig(config); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	db, err := storage.NewBadger(config.DataDir, storage.WithWarningHandler(config.StorageWarning))
	if err != nil {
		return fmt.Errorf("open restore storage: %w", err)
	}
	restoreErr := db.Restore(ctx, backup)
	closeErr := db.Close()
	if restoreErr != nil {
		restoreErr = fmt.Errorf("load repository backup: %w", restoreErr)
		if closeErr != nil {
			return errors.Join(restoreErr, fmt.Errorf("close restore storage: %w", closeErr))
		}
		return restoreErr
	}
	if closeErr != nil {
		return fmt.Errorf("close restore storage: %w", closeErr)
	}

	repo, err := Open(ctx, config)
	if err != nil {
		return fmt.Errorf("open restored repository: %w", err)
	}
	issues, scrubErr := repo.Scrub(ctx)
	repoCloseErr := repo.Close()
	if scrubErr != nil {
		scrubErr = fmt.Errorf("scrub restored repository: %w", scrubErr)
		if repoCloseErr != nil {
			return errors.Join(scrubErr, fmt.Errorf("close restored repository: %w", repoCloseErr))
		}
		return scrubErr
	}
	if repoCloseErr != nil {
		return fmt.Errorf("close restored repository: %w", repoCloseErr)
	}
	if len(issues) > 0 {
		return &RestoreIntegrityError{Issues: issues}
	}
	return nil
}
