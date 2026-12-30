package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/maintenance"
	"github.com/mexirica/strata/internal/progress"
	"github.com/mexirica/strata/internal/repository"
	"github.com/mexirica/strata/internal/storage"
	"github.com/spf13/cobra"
)

const (
	scrubCommandName         = "scrub"
	scrubAllChunksFlag       = "all-chunks"
	scrubReportFlag          = "report"
	scrubReportLabel         = "scrub report"
	scrubFindingsTempPattern = ".strata-scrub-findings-*"
	scrubReportTempPattern   = ".strata-scrub-*"
)

var (
	errScrubTooManyTargets  = fmt.Errorf("%w: scrub accepts at most one manifest CID", ErrInvalidInput)
	errScrubConflictingMode = fmt.Errorf("%w: --%s cannot be combined with a manifest CID", ErrInvalidInput, scrubAllChunksFlag)
	errScrubEmptyReportPath = fmt.Errorf("%w: report path must not be empty", ErrInvalidInput)
)

func (a *application) gcCommand() *cobra.Command {
	var dryRun bool
	command := &cobra.Command{
		Use:   "gc",
		Short: "Remove unreferenced chunks",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var report maintenance.GCReport
			var space *storage.ReclaimReport
			if err := a.runWithProgress(cmd, func(reporter progress.Reporter) error {
				return a.withRepository(cmd.Context(), func(n *repository.Repository) error {
					var err error
					report, err = n.RunGCWithProgress(cmd.Context(), dryRun, reporter)
					if err != nil {
						return fmt.Errorf("run garbage collection: %w", err)
					}
					if dryRun {
						return nil
					}
					if reporter != nil {
						if err := reporter(progress.Event{Operation: "gc", Phase: "reclaim", ChunksProcessed: int64(report.ChunksScanned),
							ManifestsProcessed: int64(report.ManifestsScanned)}); err != nil {
							return err
						}
					}
					reclaimed, err := n.ReclaimSpace(cmd.Context())
					if err != nil {
						return fmt.Errorf("garbage collection deleted %d chunks, but reclaiming disk space failed: %w", report.ChunksDeleted, err)
					}
					space = &reclaimed
					return nil
				})
			}); err != nil {
				return err
			}
			var reclaimedBytes int64
			if space != nil {
				reclaimedBytes = space.ReclaimedBytes()
			}
			if a.jsonOutput {
				var spaceData map[string]any
				if space != nil {
					spaceData = map[string]any{
						"physical_bytes_before": space.PhysicalBytesBefore,
						"physical_bytes_after":  space.PhysicalBytesAfter,
						"reclaimed_bytes":       reclaimedBytes,
					}
				}
				return a.writeSuccess(cmd, "gc", map[string]any{
					"manifests_scanned": report.ManifestsScanned,
					"chunks_referenced": report.ChunksReferenced,
					"chunks_scanned":    report.ChunksScanned,
					"chunks_deleted":    report.ChunksDeleted,
					"dry_run":           dryRun,
					"space":             spaceData,
				})
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "manifests=%d referenced=%d scanned=%d deleted=%d reclaimed_bytes=%d dry_run=%t\n",
				report.ManifestsScanned, report.ChunksReferenced, report.ChunksScanned, report.ChunksDeleted, reclaimedBytes, dryRun)
			return err
		},
	}
	command.Flags().BoolVar(&dryRun, "dry-run", false, "report without deleting chunks or reclaiming disk space")
	return command
}

func (a *application) scrubCommand() *cobra.Command {
	var reportPath string
	var allChunks bool
	command := &cobra.Command{
		Use:   scrubCommandName + " [manifest-cid]",
		Short: "Check repository or manifest integrity",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 1 {
				return errScrubTooManyTargets
			}
			if allChunks && len(args) != 0 {
				return errScrubConflictingMode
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
			if cmd.Flags().Changed(scrubReportFlag) {
				if reportPath == "" {
					return errScrubEmptyReportPath
				}
				if err := ensurePathDoesNotExist(reportPath, scrubReportLabel); err != nil {
					return err
				}
			}

			if allChunks {
				return a.scrubAllChunks(cmd, reportPath)
			}

			var issues []maintenance.ScrubIssue
			if err := a.runWithProgress(cmd, func(reporter progress.Reporter) error {
				return a.withRepository(cmd.Context(), func(n *repository.Repository) error {
					var err error
					if target == nil {
						issues, err = n.ScrubWithProgress(cmd.Context(), reporter)
					} else {
						issues, err = n.ScrubManifestWithProgress(cmd.Context(), *target, reporter)
					}
					if err != nil {
						return fmt.Errorf("scrub repository: %w", err)
					}
					return nil
				})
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
			return a.writeSuccess(cmd, scrubCommandName, data)
		},
	}
	command.Flags().BoolVar(&allChunks, scrubAllChunksFlag, false, "verify all physical chunks, including orphans")
	command.Flags().StringVar(&reportPath, scrubReportFlag, "", "save the JSON envelope to a new file")
	return command
}

type scrubResult struct {
	ManifestCID *cid.CID       `json:"manifest_cid,omitempty"`
	Issues      []scrubFinding `json:"issues"`
}

func writeScrubReport(path string, data scrubResult, integrityErr error) error {
	return publishScrubReport(path, func(writer io.Writer) error {
		if integrityErr != nil {
			return WriteJSONError(writer, integrityErr)
		}
		return WriteJSONSuccess(writer, scrubCommandName, data)
	})
}

func publishScrubReport(path string, write func(io.Writer) error) error {
	temp, err := os.CreateTemp(filepath.Dir(path), scrubReportTempPattern)
	if err != nil {
		return fmt.Errorf("create temporary scrub report for %q: %w", path, err)
	}
	defer os.Remove(temp.Name())
	defer temp.Close()

	if err := write(temp); err != nil {
		return fmt.Errorf("write scrub report %q: %w", path, err)
	}
	if err := syncAndCloseTempFile(temp, scrubReportLabel); err != nil {
		return err
	}
	if err := os.Link(temp.Name(), path); err != nil {
		return fmt.Errorf("publish scrub report %q: %w", path, err)
	}
	return nil
}

// scrubAllChunks stages diagnostics on disk so neither healthy repositories nor
// arbitrarily many findings require repository-sized heap allocations.
func (a *application) scrubAllChunks(cmd *cobra.Command, reportPath string) (err error) {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var jsonFindings, textFindings *os.File
	if a.jsonOutput || reportPath != "" {
		temp, err := os.CreateTemp("", scrubFindingsTempPattern)
		if err != nil {
			return fmt.Errorf("stage JSON scrub findings: %w", err)
		}
		defer func() { err = errors.Join(err, cleanupScrubFindings(temp)) }()
		jsonFindings = temp
	}
	if !a.jsonOutput {
		temp, err := os.CreateTemp("", scrubFindingsTempPattern)
		if err != nil {
			return fmt.Errorf("stage text scrub findings: %w", err)
		}
		defer func() { err = errors.Join(err, cleanupScrubFindings(temp)) }()
		textFindings = temp
	}

	var report maintenance.ScrubReport
	var jsonSize, textSize int64
	var scanErr error
	progressErr := a.runWithProgress(cmd, func(reporter progress.Reporter) error {
		scanErr = a.withRepository(ctx, func(repo *repository.Repository) error {
			var err error
			report, err = repo.ScrubAllChunksWithProgress(ctx, func(issue maintenance.ScrubIssue) error {
				var jsonWritten, textWritten int
				if jsonFindings != nil {
					data, err := json.Marshal(newScrubFinding(issue))
					if err != nil {
						return err
					}
					if jsonSize != 0 {
						data = append([]byte{','}, data...)
					}
					jsonWritten, err = jsonFindings.Write(data)
					if err != nil {
						return fmt.Errorf("stage JSON scrub finding: %w", err)
					}
				}
				if textFindings != nil {
					var err error
					textWritten, err = fmt.Fprintln(textFindings, issue.String())
					if err != nil {
						return fmt.Errorf("stage text scrub finding: %w", err)
					}
				}
				// Only replay complete findings, even if a temporary-file write fails.
				jsonSize += int64(jsonWritten)
				textSize += int64(textWritten)
				return nil
			}, reporter)
			if err != nil {
				return fmt.Errorf("scrub repository: %w", err)
			}
			return nil
		})
		return nil
	})
	if scanErr == nil {
		scanErr = ctx.Err()
	}
	resultErr := scanErr
	if resultErr == nil && report.Issues > 0 {
		resultErr = &classifiedError{err: integrityIssueCountError(report.Issues), category: CategoryCorruption}
	}
	writeEnvelope := func(w io.Writer) error {
		return writeAllChunksEnvelope(w, io.NewSectionReader(jsonFindings, 0, jsonSize), report, resultErr)
	}
	if scanErr == nil && reportPath != "" {
		if err := publishScrubReport(reportPath, writeEnvelope); err != nil {
			resultErr = err
		}
	}
	if a.jsonOutput {
		if resultErr == nil {
			return errors.Join(writeEnvelope(cmd.OutOrStdout()), progressErr)
		}
		if err := writeEnvelope(cmd.ErrOrStderr()); err != nil {
			return &jsonExecutionError{err: errors.Join(resultErr, fmt.Errorf("write JSON error: %w", err), progressErr)}
		}
		return &jsonExecutionError{err: errors.Join(resultErr, progressErr)}
	}
	if _, err := io.Copy(cmd.OutOrStdout(), io.NewSectionReader(textFindings, 0, textSize)); err != nil {
		return errors.Join(err, resultErr, progressErr)
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "issues=%d scanned=%d reachable=%d orphan=%d unknown=%d reachable_damage=%d orphan_damage=%d unknown_damage=%d reachability_complete=%t\n", report.Issues, report.ChunksScanned, report.ReachableChunks, report.OrphanChunks, report.UnknownChunks, report.ReachableDamage, report.OrphanDamage, report.UnknownDamage, report.ReachabilityComplete); err != nil {
		return errors.Join(err, resultErr, progressErr)
	}
	return errors.Join(resultErr, progressErr)
}

func cleanupScrubFindings(file *os.File) error {
	var err error
	if closeErr := file.Close(); closeErr != nil {
		err = fmt.Errorf("close temporary scrub findings: %w", closeErr)
	}
	if removeErr := os.Remove(file.Name()); removeErr != nil {
		err = errors.Join(err, fmt.Errorf("remove temporary scrub findings: %w", removeErr))
	}
	return err
}
