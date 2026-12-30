// Package cli provides Strata's command-line interface.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/mexirica/strata/internal/repository"
	"github.com/spf13/cobra"
)

const repositoryShutdownTimeout = 5 * time.Second
const signalResetAckFDEnv = "STRATA_TEST_SIGNAL_RESET_ACK_FD"

type application struct {
	configPath          string
	jsonOutput          bool
	quiet               bool
	noProgress          bool
	operationLog        bool
	operationCounts     map[string]operationCount
	warningMu           sync.Mutex
	storageWarnings     map[string]int
	closeRepositoryFunc func(*repository.Repository) error
	terminalCheck       func(int) bool
}

// NewRootCommand constructs an independent CLI command tree.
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
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return fmt.Errorf("%w: %w", ErrInvalidInput, err)
	})
	root.PersistentFlags().StringVar(&app.configPath, "config", "strata.yaml", "configuration file")
	root.PersistentFlags().BoolVar(&app.jsonOutput, "json", false, "emit the Strata JSON protocol")
	root.PersistentFlags().BoolVar(&app.quiet, "quiet", false, "disable progress; keep command results and errors")
	root.PersistentFlags().BoolVar(&app.noProgress, "no-progress", false, "disable terminal progress display")
	root.PersistentFlags().BoolVar(&app.operationLog, "operation-log", false, "emit JSON operation logs to stderr for gc, scrub, backup, and restore")
	root.AddCommand(
		app.initCommand(),
		app.addCommand(),
		app.getCommand(),
		app.listCommand(),
		app.removeCommand(),
		app.infoCommand(),
		app.inspectCommand(),
		app.similarityCommand(),
		app.observeOperation(app.backupCommand()),
		app.observeOperation(app.restoreCommand()),
		app.observeOperation(app.gcCommand()),
		app.observeOperation(app.scrubCommand()),
	)
	return root
}

// Execute runs the CLI and writes failures to stderr in JSON mode. IsJSONError
// identifies errors already emitted, so callers can avoid duplicate diagnostics.
func Execute() error {
	app := &application{}
	root := newRootCommand(app)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	resetDone := make(chan struct{})
	defer close(resetDone)
	go func() {
		select {
		case <-ctx.Done():
			// Restore default signal behavior after the first signal so a
			// second Ctrl-C/SIGTERM can terminate blocked non-context-aware I/O.
			stop()
			ackSignalResetForTesting()
		case <-resetDone:
		}
	}()
	err := root.ExecuteContext(ctx)
	if err != nil && app.jsonOutput && !IsJSONError(err) {
		if writeErr := WriteJSONError(root.ErrOrStderr(), err); writeErr != nil {
			return errors.Join(err, fmt.Errorf("write JSON error: %w", writeErr))
		}
		return &jsonExecutionError{err: err}
	}
	return err
}

func (a *application) writeSuccess(cmd *cobra.Command, command string, data any) error {
	if a.jsonOutput {
		return WriteJSONSuccess(cmd.OutOrStdout(), command, data)
	}
	return nil
}

// withRepository owns the repository lifetime for one command. An operation failure
// and a close failure are both retained, with the operation failure first.
func (a *application) withRepository(ctx context.Context, operation func(*repository.Repository) error) error {
	return a.withRepositoryMode(ctx, false, operation)
}

func (a *application) withRepositoryMode(ctx context.Context, readOnly bool, operation func(*repository.Repository) error) error {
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
	repoConfig.StorageWarning = a.recordStorageWarning
	openRepository := repository.Open
	if readOnly {
		openRepository = repository.OpenReadOnly
	}
	repo, err := openRepository(ctx, repoConfig)
	if err != nil {
		return fmt.Errorf("open repository: %w", err)
	}
	operationErr := operation(repo)
	if closeErr := a.closeRepository(repo); closeErr != nil {
		return errors.Join(operationErr, fmt.Errorf("close repository %q: %w", repoConfig.DataDir, closeErr))
	}
	return operationErr
}

func (a *application) recordStorageWarning(event string) {
	a.warningMu.Lock()
	defer a.warningMu.Unlock()
	if a.storageWarnings == nil {
		a.storageWarnings = make(map[string]int)
	}
	a.storageWarnings[event]++
}

// takeStorageWarnings returns and clears the warning counts.
func (a *application) takeStorageWarnings() map[string]int {
	a.warningMu.Lock()
	defer a.warningMu.Unlock()
	warnings := a.storageWarnings
	a.storageWarnings = nil
	return warnings
}

func (a *application) closeRepository(repo *repository.Repository) error {
	if a.closeRepositoryFunc != nil {
		return a.closeRepositoryFunc(repo)
	}
	ctx, cancel := context.WithTimeout(context.Background(), repositoryShutdownTimeout)
	defer cancel()
	return repo.Shutdown(ctx)
}

func ackSignalResetForTesting() {
	fdValue := os.Getenv(signalResetAckFDEnv)
	if fdValue == "" {
		return
	}
	fd, err := strconv.Atoi(fdValue)
	if err != nil {
		return
	}
	file := os.NewFile(uintptr(fd), "signal-reset-ack")
	if file == nil {
		return
	}
	_, _ = file.Write([]byte{1})
	_ = file.Close()
}
