package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/mexirica/strata/internal/content/cid"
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
	var reportPath string
	command := &cobra.Command{
		Use:   "scrub [manifest-cid]",
		Short: "Check repository or manifest integrity",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 1 {
				return fmt.Errorf("%w: scrub accepts at most one manifest CID", ErrInvalidInput)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			var target *cid.CID
			if len(args) == 1 {
				value, err := cid.ParseCID(args[0])
				if err != nil {
					return fmt.Errorf("%w: parse manifest CID: %w", ErrInvalidInput, err)
				}
				target = &value
			}
			if cmd.Flags().Changed("report") {
				if reportPath == "" {
					return fmt.Errorf("%w: report path must not be empty", ErrInvalidInput)
				}
				if err := ensurePathDoesNotExist(reportPath, "scrub report"); err != nil {
					return err
				}
			}

			var issues []maintenance.ScrubIssue
			if err := a.withRepository(cmd.Context(), func(n *repository.Repository) error {
				var err error
				if target == nil {
					issues, err = n.Scrub(cmd.Context())
				} else {
					issues, err = n.ScrubManifest(cmd.Context(), *target)
				}
				if err != nil {
					return fmt.Errorf("scrub repository: %w", err)
				}
				return nil
			}); err != nil {
				return NewIntegrityError(err, issues)
			}

			data := scrubResult{ManifestCID: target, Issues: []scrubFinding{}}
			var integrityErr error
			if len(issues) > 0 {
				integrityErr = NewIntegrityError(nil, issues)
			}
			if reportPath != "" {
				if err := writeScrubReport(reportPath, data, integrityErr); err != nil {
					return NewIntegrityError(err, issues)
				}
			}
			if !a.jsonOutput {
				for _, issue := range issues {
					if _, err := fmt.Fprintln(cmd.OutOrStdout(), issue.String()); err != nil {
						return NewIntegrityError(err, issues)
					}
				}
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "issues=%d\n", len(issues)); err != nil {
					return NewIntegrityError(err, issues)
				}
			}
			if integrityErr != nil {
				return integrityErr
			}
			return a.writeSuccess(cmd, "scrub", data)
		},
	}
	command.Flags().StringVar(&reportPath, "report", "", "save the JSON envelope to a new file")
	return command
}

type scrubResult struct {
	ManifestCID *cid.CID       `json:"manifest_cid,omitempty"`
	Issues      []scrubFinding `json:"issues"`
}

func writeScrubReport(path string, data scrubResult, integrityErr error) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".strata-scrub-*")
	if err != nil {
		return fmt.Errorf("create temporary scrub report for %q: %w", path, err)
	}
	defer os.Remove(temp.Name())
	defer temp.Close()

	if integrityErr == nil {
		err = WriteJSONSuccess(temp, "scrub", data)
	} else {
		err = WriteJSONError(temp, integrityErr)
	}
	if err != nil {
		return fmt.Errorf("write scrub report %q: %w", path, err)
	}
	if err := syncAndCloseTempFile(temp, "scrub report"); err != nil {
		return err
	}
	if err := os.Link(temp.Name(), path); err != nil {
		return fmt.Errorf("publish scrub report %q: %w", path, err)
	}
	return nil
}
