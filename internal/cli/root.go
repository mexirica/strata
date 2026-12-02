// Package cli provides Strata's command-line interface.
package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/mexirica/strata/internal/repository"
	"github.com/spf13/cobra"
)

type application struct {
	configPath          string
	closeRepositoryFunc func(*repository.Repository) error
}

func NewRootCommand() *cobra.Command {
	return newRootCommand(&application{})
}

func newRootCommand(app *application) *cobra.Command {
	root := &cobra.Command{
		Use:           "strata",
		Short:         "Content-addressed file storage",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&app.configPath, "config", "strata.yaml", "configuration file")
	root.AddCommand(
		app.initCommand(),
		app.addCommand(),
		app.getCommand(),
		app.listCommand(),
		app.removeCommand(),
		app.backupCommand(),
		app.restoreCommand(),
		app.gcCommand(),
		app.scrubCommand(),
	)
	return root
}

func Execute() error {
	return NewRootCommand().Execute()
}

// withRepository owns the repository lifetime for one command. An operation failure
// and a close failure are both retained, with the operation failure first.
func (a *application) withRepository(ctx context.Context, operation func(*repository.Repository) error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	cfg, err := loadConfig(a.configPath)
	if err != nil {
		return err
	}
	repoConfig, err := cfg.repositoryConfig()
	if err != nil {
		return err
	}
	repo, err := repository.Open(ctx, repoConfig)
	if err != nil {
		return fmt.Errorf("open repository: %w", err)
	}
	operationErr := operation(repo)
	if closeErr := a.closeRepository(repo); closeErr != nil {
		return errors.Join(operationErr, fmt.Errorf("close repository %q: %w", repoConfig.DataDir, closeErr))
	}
	return operationErr
}

func (a *application) closeRepository(repo *repository.Repository) error {
	if a.closeRepositoryFunc != nil {
		return a.closeRepositoryFunc(repo)
	}
	return repo.Close()
}
