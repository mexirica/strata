package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/dustin/go-humanize"
	"github.com/mexirica/strata/internal/maintenance"
	"github.com/mexirica/strata/internal/repository"
	"github.com/spf13/cobra"
)

func (a *application) inspectCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "inspect",
		Short: "Report repository storage and deduplication",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var report maintenance.InspectionReport
			if err := a.withRepository(cmd.Context(), func(repo *repository.Repository) error {
				var err error
				report, err = repo.Inspect(cmd.Context())
				return err
			}); err != nil {
				return fmt.Errorf("inspect repository: %w", err)
			}
			if a.jsonOutput {
				return a.writeSuccess(cmd, "inspect", report)
			}
			return writeInspectionReport(cmd.OutOrStdout(), report)
		},
	}
}

func (a *application) similarityCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "similarity <name-or-cid-a> <name-or-cid-b>",
		Short: "Compare chunks shared by two stored objects",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			var report maintenance.SimilarityReport
			if err := a.withRepository(cmd.Context(), func(repo *repository.Repository) error {
				var err error
				report, err = repo.Similarity(cmd.Context(), args[0], args[1])
				return err
			}); err != nil {
				return fmt.Errorf("compare stored objects: %w", err)
			}
			if a.jsonOutput {
				return a.writeSuccess(cmd, "similarity", report)
			}
			return writeSimilarityReport(cmd.OutOrStdout(), report)
		},
	}
}

func writeInspectionReport(writer io.Writer, report maintenance.InspectionReport) error {
	ratio := "n/a"
	if report.DeduplicationRatio != nil {
		ratio = fmt.Sprintf("%.2fx", *report.DeduplicationRatio)
	}
	saved := humanize.Bytes(uint64(report.SavedBytes))
	if report.SavedBytes < 0 {
		saved = "-" + humanize.Bytes(uint64(-report.SavedBytes))
	}
	var output strings.Builder
	fmt.Fprintf(&output, "Strata Storage Report\n\nLogical Storage:     %s\nPhysical Storage:    %s\nSpace Saved:         %s\nDeduplication Ratio: %s\n\nTotal Objects:       %d\nUnique Chunks:       %d\nShared Chunks:       %d\n",
		humanize.Bytes(uint64(report.LogicalBytes)), humanize.Bytes(uint64(report.PhysicalBytes)), saved, ratio,
		report.TotalObjects, report.UniqueChunks, report.SharedChunks)
	if len(report.MostDeduplicated) != 0 {
		fmt.Fprintln(&output, "\nMost Deduplicated Objects:")
		for _, object := range report.MostDeduplicated {
			fmt.Fprintf(&output, "  %q  %.1f%%  %s\n", object.Name, object.Deduplication, object.CID)
		}
	}
	_, err := fmt.Fprint(writer, output.String())
	return err
}

func writeSimilarityReport(writer io.Writer, report maintenance.SimilarityReport) error {
	_, err := fmt.Fprintf(writer, "Content Similarity\n\nFile A: %q\nFile B: %q\n\nShared Chunks:   %d\nUnique Chunks A: %d\nUnique Chunks B: %d\n\nShared Content:  %.1f%%\n",
		report.FileA, report.FileB, report.SharedChunks, report.UniqueChunksA, report.UniqueChunksB, report.SharedContent)
	return err
}
