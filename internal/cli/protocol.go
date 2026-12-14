package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/mexirica/strata/internal/content/cas"
	"github.com/mexirica/strata/internal/content/chunker"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/file"
	"github.com/mexirica/strata/internal/maintenance"
	"github.com/mexirica/strata/internal/repository"
	"github.com/mexirica/strata/internal/repository/metadata"
	"github.com/mexirica/strata/internal/storage"
	"github.com/spf13/cobra"
)

const (
	// SchemaVersion identifies the version of the CLI JSON envelopes.
	SchemaVersion = "strata.v1"

	// ExitSuccess through ExitIO are the stable CLI process exit codes.
	ExitSuccess      = 0
	ExitUnknown      = 1
	ExitInvalidInput = 2
	ExitConflict     = 3
	ExitCorruption   = 4
	ExitCancellation = 5
	ExitIO           = 6
)

var (
	// ErrInvalidInput identifies rejected arguments, configuration, or input data.
	ErrInvalidInput = errors.New("invalid input")
	// ErrConflict identifies incompatible repository or destination state.
	ErrConflict = errors.New("operation conflict")
	// ErrCorruption identifies failed integrity verification.
	ErrCorruption = errors.New("data corruption")
)

// ErrorCategory is a stable machine-readable CLI error classification.
type ErrorCategory string

// CLI error categories are independent of the selected output format.
const (
	CategoryInvalidInput ErrorCategory = "invalid_input"
	CategoryConflict     ErrorCategory = "conflict"
	CategoryCorruption   ErrorCategory = "corruption"
	CategoryCancellation ErrorCategory = "cancellation"
	CategoryIO           ErrorCategory = "io"
	CategoryUnknown      ErrorCategory = "unknown"
)

// ResultEnvelope describes one successful command result on stdout.
type ResultEnvelope struct {
	Schema  string `json:"schema"`
	OK      bool   `json:"ok"`
	Command string `json:"command"`
	Data    any    `json:"data"`
}

// ErrorEnvelope describes one command failure on stderr.
type ErrorEnvelope struct {
	Schema string              `json:"schema"`
	OK     bool                `json:"ok"`
	Error  ErrorEnvelopeDetail `json:"error"`
}

// ErrorEnvelopeDetail includes optional structured diagnostics for a failure.
type ErrorEnvelopeDetail struct {
	Code    ErrorCategory `json:"code"`
	Message string        `json:"message"`
	Details any           `json:"details,omitempty"`
}

type classifiedError struct {
	err      error
	category ErrorCategory
	details  any
}

func (e *classifiedError) Error() string { return e.err.Error() }
func (e *classifiedError) Unwrap() error { return e.err }

func classifyError(err error) (ErrorCategory, any) {
	return classifyErrorDetails(err, true)
}

func classifyErrorDetails(err error, includeDetails bool) (ErrorCategory, any) {
	if err == nil {
		return CategoryUnknown, nil
	}
	var classified *classifiedError
	if errors.As(err, &classified) {
		if includeDetails {
			return classified.category, classified.details
		}
		return classified.category, nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return CategoryCancellation, nil
	}
	var restoreIntegrity *repository.RestoreIntegrityError
	if errors.As(err, &restoreIntegrity) {
		if includeDetails {
			return CategoryCorruption, scrubIssueDetails(restoreIntegrity.Issues)
		}
		return CategoryCorruption, nil
	}
	if errors.Is(err, ErrInvalidInput) ||
		errors.Is(err, repository.ErrInvalidConfig) ||
		errors.Is(err, cid.ErrInvalidCID) ||
		errors.Is(err, cid.ErrUnsupportedAlgorithm) ||
		errors.Is(err, cas.ErrInvalidCID) ||
		errors.Is(err, cas.ErrInvalidConfig) ||
		errors.Is(err, chunker.ErrInvalidConfig) ||
		errors.Is(err, file.ErrInvalidConfig) ||
		errors.Is(err, file.ErrInvalidName) ||
		errors.Is(err, file.ErrFileTooLarge) ||
		errors.Is(err, file.ErrTooManyChunks) ||
		errors.Is(err, file.ErrInvalidManifest) ||
		errors.Is(err, file.ErrUnsupportedVersion) ||
		errors.Is(err, maintenance.ErrInvalidConfig) ||
		errors.Is(err, metadata.ErrInvalidRepositoryMetadata) ||
		errors.Is(err, metadata.ErrUnsupportedRepositoryVersion) {
		return CategoryInvalidInput, nil
	}
	if errors.Is(err, ErrConflict) ||
		errors.Is(err, repository.ErrAlreadyInUse) ||
		errors.Is(err, storage.ErrAlreadyInUse) ||
		errors.Is(err, maintenance.ErrAmbiguousObject) ||
		errors.Is(err, storage.ErrContentMismatch) ||
		errors.Is(err, metadata.ErrIncompatibleRepository) ||
		errors.Is(err, metadata.ErrLegacyRepository) {
		return CategoryConflict, nil
	}
	if errors.Is(err, ErrCorruption) ||
		errors.Is(err, maintenance.ErrMissingChunk) ||
		errors.Is(err, cas.ErrCorruptedChunk) ||
		errors.Is(err, file.ErrCorruptedManifest) ||
		errors.Is(err, file.ErrChunkSizeMismatch) ||
		errors.Is(err, file.ErrManifestSizeMismatch) ||
		errors.Is(err, metadata.ErrCorruptedRepositoryMetadata) {
		return CategoryCorruption, nil
	}
	if errors.Is(err, os.ErrExist) {
		return CategoryConflict, nil
	}
	if errors.Is(err, storage.ErrNoSpace) ||
		errors.Is(err, storage.ErrNotFound) ||
		errors.Is(err, storage.ErrClosed) ||
		errors.Is(err, syscall.ENOSPC) ||
		errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, os.ErrPermission) ||
		errors.Is(err, io.EOF) {
		return CategoryIO, nil
	}
	var pathErr *os.PathError
	var linkErr *os.LinkError
	var syscallErr *os.SyscallError
	var errno syscall.Errno
	if errors.As(err, &pathErr) || errors.As(err, &linkErr) || errors.As(err, &syscallErr) || errors.As(err, &errno) {
		return CategoryIO, nil
	}
	return CategoryUnknown, nil
}

// ExitCode maps a command error to its stable exit code; nil means success.
func ExitCode(err error) int {
	if err == nil {
		return ExitSuccess
	}
	category, _ := classifyError(err)
	switch category {
	case CategoryInvalidInput:
		return ExitInvalidInput
	case CategoryConflict:
		return ExitConflict
	case CategoryCorruption:
		return ExitCorruption
	case CategoryCancellation:
		return ExitCancellation
	case CategoryIO:
		return ExitIO
	default:
		return ExitUnknown
	}
}

// WriteJSONSuccess writes one result envelope without closing writer.
// Encoding or write failures are returned and may leave partial output.
func WriteJSONSuccess(writer io.Writer, command string, data any) error {
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(ResultEnvelope{
		Schema:  SchemaVersion,
		OK:      true,
		Command: command,
		Data:    data,
	})
}

// WriteJSONError writes one error envelope without closing writer. err must be
// non-nil. Encoding or write failures are returned and may leave partial output.
func WriteJSONError(writer io.Writer, err error) error {
	category, details := classifyError(err)
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(ErrorEnvelope{
		Schema: SchemaVersion,
		OK:     false,
		Error: ErrorEnvelopeDetail{
			Code:    category,
			Message: err.Error(),
			Details: details,
		},
	})
}

// NewIntegrityError attaches scrub diagnostics to an interrupted check, or
// classifies findings from a completed check as corruption when err is nil.
func NewIntegrityError(err error, issues []maintenance.ScrubIssue) error {
	category := CategoryCorruption
	if err == nil {
		err = integrityIssueCountError(len(issues))
	} else {
		category, _ = classifyError(err)
		if len(issues) == 0 {
			return err
		}
	}
	return &classifiedError{err: err, category: category, details: scrubIssueDetails(issues)}
}

func integrityIssueCountError(count int) error {
	return fmt.Errorf("repository integrity check found %d issue(s)", count)
}

type scrubFinding struct {
	Kind         string `json:"kind"`
	ManifestCID  string `json:"manifest_cid,omitempty"`
	ChunkCID     string `json:"chunk_cid,omitempty"`
	Error        string `json:"error,omitempty"`
	Reachability string `json:"reachability,omitempty"`
}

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

type jsonExecutionError struct {
	err error
}

func (e *jsonExecutionError) Error() string { return e.err.Error() }
func (e *jsonExecutionError) Unwrap() error { return e.err }

// IsJSONError reports whether Execute has already written err as JSON to stderr.
func IsJSONError(err error) bool {
	var jsonErr *jsonExecutionError
	return errors.As(err, &jsonErr)
}

func exactArgs(n int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) != n {
			return fmt.Errorf("%w: accepts %d arg(s), received %d", ErrInvalidInput, n, len(args))
		}
		return nil
	}
}

func noArgs(cmd *cobra.Command, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("%w: accepts no args, received %d", ErrInvalidInput, len(args))
	}
	return nil
}
