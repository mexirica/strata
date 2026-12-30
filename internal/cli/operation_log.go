package cli

import (
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/spf13/cobra"
)

type operationCount struct {
	success uint64
	failure uint64
}

func (a *application) observeOperation(command *cobra.Command) *cobra.Command {
	operation, run := command.Name(), command.RunE
	command.RunE = func(cmd *cobra.Command, args []string) error {
		var logger *slog.Logger
		if a.operationLog {
			logger = slog.New(slog.NewJSONHandler(cmd.ErrOrStderr(), nil)).With("operation", operation)
			logger.Info("operation_start")
		}

		start := time.Now()
		err := run(cmd, args)
		duration := time.Since(start)

		if a.operationCounts == nil {
			a.operationCounts = make(map[string]operationCount)
		}
		count := a.operationCounts[operation]
		result := "success"
		if err == nil {
			count.success++
		} else {
			count.failure++
			result = "failure"
		}
		a.operationCounts[operation] = count

		if logger != nil {
			warnings := a.takeStorageWarnings()
			for _, event := range slices.Sorted(maps.Keys(warnings)) {
				logger.Warn("storage_warning", "event", event, "count", warnings[event])
			}
			logger = logger.With("duration_ms", duration.Milliseconds(), "result", result,
				"success_count", count.success, "failure_count", count.failure)
			if err != nil {
				// Use only the category; error messages and details may contain private data.
				category, _ := classifyErrorDetails(err, false)
				logger.Error("operation_complete", "error", category)
			} else {
				logger.Info("operation_complete")
			}
		}
		return err
	}
	return command
}
