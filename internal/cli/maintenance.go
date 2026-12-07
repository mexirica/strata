package cli

import (
	"fmt"

	"github.com/mexirica/strata/internal/maintenance"
	"github.com/mexirica/strata/internal/repository"
	"github.com/spf13/cobra"
)

func (a *application) gcCommand() *cobra.Command {
	var dryRun bool
	command := &cobra.Command{
		Use:   "gc",
		Short: "Remove unreferenced chunks",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var report maintenance.GCReport
			if err := a.withRepository(cmd.Context(), func(n *repository.Repository) error {
				var err error
				report, err = n.RunGC(cmd.Context(), dryRun)
				if err != nil {
					return fmt.Errorf("run garbage collection: %w", err)
				}
				return nil
			}); err != nil {
				return err
			}
			if a.jsonOutput {
				return a.writeSuccess(cmd, "gc", map[string]any{
					"manifests_scanned": report.ManifestsScanned,
					"chunks_referenced": report.ChunksReferenced,
					"chunks_scanned":    report.ChunksScanned,
					"chunks_deleted":    report.ChunksDeleted,
					"dry_run":           dryRun,
				})
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "manifests=%d referenced=%d scanned=%d deleted=%d dry_run=%t\n",
				report.ManifestsScanned, report.ChunksReferenced, report.ChunksScanned, report.ChunksDeleted, dryRun)
			return err
		},
	}
	command.Flags().BoolVar(&dryRun, "dry-run", false, "report without deleting chunks")
	return command
}

func (a *application) scrubCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "scrub",
		Short: "Check repository integrity",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.withRepository(cmd.Context(), func(n *repository.Repository) error {
				issues, err := n.Scrub(cmd.Context())
				if err != nil {
					return NewIntegrityError(fmt.Errorf("scrub repository: %w", err), issues)
				}
				if a.jsonOutput {
					if len(issues) > 0 {
						return NewIntegrityError(nil, issues)
					}
					return nil
				}
				for _, issue := range issues {
					fmt.Fprintln(cmd.OutOrStdout(), issue.String())
				}
				fmt.Fprintf(cmd.OutOrStdout(), "issues=%d\n", len(issues))
				if len(issues) > 0 {
					return NewIntegrityError(fmt.Errorf("repository integrity check found %d issue(s)", len(issues)), issues)
				}
				return nil
			}); err != nil {
				return err
			}
			return a.writeSuccess(cmd, "scrub", map[string]any{"issues": []map[string]any{}})
		},
	}
}
