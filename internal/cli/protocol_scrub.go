package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/mexirica/strata/internal/maintenance"
)

func scrubIssueDetails(issues []maintenance.ScrubIssue) []scrubFinding {
	if len(issues) == 0 {
		return nil
	}
	details := make([]scrubFinding, 0, len(issues))
	for _, issue := range issues {
		details = append(details, newScrubFinding(issue))
	}
	return details
}

func newScrubFinding(issue maintenance.ScrubIssue) scrubFinding {
	item := scrubFinding{Kind: issue.Kind.String(), Reachability: string(issue.Reachability)}
	if issue.ManifestCID != nil {
		item.ManifestCID = issue.ManifestCID.String()
	}
	if issue.ChunkCID != nil {
		item.ChunkCID = issue.ChunkCID.String()
	}
	if issue.Err != nil {
		item.Error = issue.Err.Error()
	}
	return item
}

func writeAllChunksEnvelope(writer io.Writer, findings io.Reader, report maintenance.ScrubReport, resultErr error) error {
	summary, err := json.Marshal(struct {
		ManifestsScanned     int  `json:"manifests_scanned"`
		ChunksScanned        int  `json:"chunks_scanned"`
		ReachableChunks      int  `json:"reachable_chunks"`
		OrphanChunks         int  `json:"orphan_chunks"`
		UnknownChunks        int  `json:"unknown_chunks"`
		ReachableDamage      int  `json:"reachable_damage"`
		OrphanDamage         int  `json:"orphan_damage"`
		UnknownDamage        int  `json:"unknown_damage"`
		Issues               int  `json:"issue_count"`
		ReachabilityComplete bool `json:"reachability_complete"`
	}(report))
	if err != nil {
		return err
	}
	if resultErr == nil {
		_, err = fmt.Fprintf(writer, `{"schema":%q,"ok":true,"command":%q,"data":{"all_chunks":true,"summary":%s,"issues":[`, SchemaVersion, scrubCommandName, summary)
	} else {
		category, _ := classifyError(resultErr)
		message, marshalErr := json.Marshal(resultErr.Error())
		if marshalErr != nil {
			return marshalErr
		}
		_, err = fmt.Fprintf(writer, `{"schema":%q,"ok":false,"error":{"code":%q,"message":%s,"details":{"all_chunks":true,"summary":%s,"issues":[`, SchemaVersion, category, message, summary)
	}
	if err != nil {
		return err
	}
	if _, err := io.Copy(writer, findings); err != nil {
		return err
	}
	suffix := "]}}\n"
	if resultErr != nil {
		suffix = "]}}}\n"
	}
	_, err = io.WriteString(writer, suffix)
	return err
}
