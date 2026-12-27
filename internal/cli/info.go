package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mexirica/strata/internal/repository"
	"github.com/mexirica/strata/internal/repository/metadata"
	"github.com/spf13/cobra"
)

func (a *application) infoCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Show repository configuration, capacity, and maintenance history",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var report repository.InfoReport
			if err := a.withRepositoryMode(cmd.Context(), true, func(repo *repository.Repository) error {
				var err error
				report, err = repo.Info(cmd.Context())
				return err
			}); err != nil {
				return fmt.Errorf("read repository info: %w", err)
			}
			if a.jsonOutput {
				return a.writeSuccess(cmd, "info", report)
			}
			return writeInfoReport(cmd.OutOrStdout(), report)
		},
	}
}

func writeInfoReport(writer io.Writer, report repository.InfoReport) error {
	var output strings.Builder
	cfg := report.Config
	fmt.Fprintf(&output, "Repository Information\n\nFormat Version: %d\nManifest Format Version: %d\nCreated At: %s\nData Directory: %s\nHash Algorithm: %s\nChunking: %s (min=%d B target=%d B max=%d B)\nMax File Size: %d B\nMax Chunks: %d\nMax Name Bytes: %d B\nMax Concurrent Ingestions: %d\nMax Concurrent Maintenance: %d\n",
		report.FormatVersion, report.ManifestFormatVersion, report.CreatedAt.Format(time.RFC3339Nano),
		cfg.DataDir, cfg.HashAlgorithm, cfg.Chunking.Algorithm, cfg.Chunking.MinSize, cfg.Chunking.NormalSize, cfg.Chunking.MaxSize,
		cfg.MaxFileSize, cfg.MaxChunks, cfg.MaxNameBytes, cfg.MaxConcurrentIngestions, cfg.MaxConcurrentMaintenance)
	ratio := "n/a"
	if report.DeduplicationRatio != nil {
		ratio = fmt.Sprintf("%.2fx", *report.DeduplicationRatio)
	}
	fmt.Fprintf(&output, "\nManifests: %d\nChunks: %d\nLogical Bytes: %d B\nUnique Bytes: %d B\nPhysical Space: %d B\nAvailable Space: %d B\nDeduplication Ratio: %s\n",
		report.ManifestCount, report.ChunkCount, report.LogicalBytes, report.UniqueBytes, report.PhysicalBytes, report.AvailableBytes, ratio)
	for _, entry := range []struct {
		name string
		run  *metadata.MaintenanceRun
	}{{"GC", report.Maintenance.GC}, {"Scrub", report.Maintenance.Scrub}, {"Backup Stream", report.Maintenance.Backup}} {
		if entry.run == nil {
			fmt.Fprintf(&output, "Latest %s: unavailable\n", entry.name)
		} else {
			fmt.Fprintf(&output, "Latest %s: %s (%s)\n", entry.name, entry.run.CompletedAt.Format(time.RFC3339Nano), entry.run.Outcome)
		}
	}
	_, err := io.WriteString(writer, output.String())
	return err
}
