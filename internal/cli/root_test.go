package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/repository"
	"github.com/mexirica/strata/internal/repository/metadata"
	"github.com/mexirica/strata/internal/storage"
)

func TestCLI_ScrubProtocol(t *testing.T) {
	for _, tc := range []struct {
		name       string
		json       bool
		corrupt    bool
		closeError bool
		wantExit   int
	}{
		{name: "JSON success", json: true, wantExit: ExitSuccess},
		{name: "JSON close failure", json: true, closeError: true, wantExit: ExitIO},
		{name: "close failure with findings", json: true, closeError: true, corrupt: true, wantExit: ExitIO},
		{name: "plain findings", corrupt: true, wantExit: ExitCorruption},
		{name: "JSON findings", json: true, corrupt: true, wantExit: ExitCorruption},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "strata.yaml")
			executeCommand(t, "--config", configPath, "init")
			if tc.corrupt {
				insertCorruptedManifest(t, filepath.Join(filepath.Dir(configPath), ".strata", "data"))
			}
			var stdout bytes.Buffer
			app := &application{closeRepositoryFunc: func(repo *repository.Repository) error {
				if tc.json && stdout.Len() != 0 {
					t.Errorf("scrub emitted JSON before repository close: %q", stdout.String())
				}
				if err := repo.Close(); err != nil {
					return err
				}
				if tc.closeError {
					return syscall.EIO
				}
				return nil
			}}
			command := newRootCommand(app)
			command.SetOut(&stdout)
			command.SetArgs([]string{"--config", configPath, fmt.Sprintf("--json=%t", tc.json), "scrub"})
			err := command.Execute()
			if ExitCode(err) != tc.wantExit {
				t.Fatalf("scrub error = %v, exit = %d, want %d", err, ExitCode(err), tc.wantExit)
			}
			if tc.json && err != nil && stdout.Len() != 0 {
				t.Fatalf("scrub failure wrote stdout: %q", stdout.String())
			}
			if tc.json && err == nil && stdout.String() != "{\"schema\":\"strata.v1\",\"ok\":true,\"command\":\"scrub\",\"data\":{\"issues\":[]}}\n" {
				t.Fatalf("scrub success envelope = %q", stdout.String())
			}
			if !tc.json && (!strings.Contains(stdout.String(), "kind=corrupted_manifest") || !strings.HasSuffix(stdout.String(), "issues=1\n")) {
				t.Fatalf("plain scrub output changed: %q", stdout.String())
			}
		})
	}
}

func TestCLI_ScrubAllChunks(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "strata.yaml")
	executeCommand(t, "--config", config, "init")
	input := filepath.Join(dir, "input")
	if err := os.WriteFile(input, []byte("file content"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := strings.TrimSpace(executeCommand(t, "--config", config, "add", input))
	invalid := NewRootCommand()
	invalid.SetArgs([]string{"--config", config, "scrub", "--all-chunks", manifest})
	if err := invalid.Execute(); ExitCode(err) != ExitInvalidInput {
		t.Fatalf("combined options should fail: %v", err)
	}

	healthy := executeCommand(t, "--config", config, "scrub", "--all-chunks", "--json")
	var success struct {
		OK   bool `json:"ok"`
		Data struct {
			Issues  []scrubFinding `json:"issues"`
			Summary struct {
				Reachable int `json:"reachable_chunks"`
			} `json:"summary"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(healthy), &success); err != nil || !success.OK || success.Data.Summary.Reachable != 1 ||
		success.Data.Issues == nil || len(success.Data.Issues) != 0 {
		t.Fatalf("unexpected healthy report: %q (%v)", healthy, err)
	}

	executeCommand(t, "--config", config, "remove", manifest)
	db, err := storage.NewBadger(filepath.Join(dir, ".strata", "data"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	keys, _, listErr := db.ListKeysPage(ctx, []byte("chunk:"), nil, 2)
	if listErr != nil || len(keys) != 1 {
		_ = db.Close()
		t.Fatalf("expected one orphan: %v, %v", keys, listErr)
	}
	putErr := db.Put(ctx, keys[0], []byte("tampered"))
	if err := errors.Join(putErr, db.Close()); err != nil {
		t.Fatal(err)
	}
	if got := executeCommand(t, "--config", config, "scrub"); got != "issues=0\n" {
		t.Fatalf("default scrub reported an orphan: %q", got)
	}

	path := filepath.Join(dir, "scrub.json")
	var stdout, stderr bytes.Buffer
	cmd := NewRootCommand()
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--config", config, "scrub", "--all-chunks", "--json", "--report", path})
	if err := cmd.Execute(); ExitCode(err) != ExitCorruption || !IsJSONError(err) || stdout.Len() != 0 {
		t.Fatalf("exit=%d, stdout=%q, err=%v", ExitCode(err), &stdout, err)
	}
	type scrubErrorEnvelope struct {
		Schema string `json:"schema"`
		OK     bool   `json:"ok"`
		Error  struct {
			Code    string `json:"code"`
			Details struct {
				AllChunks bool           `json:"all_chunks"`
				Issues    []scrubFinding `json:"issues"`
				Counts    struct {
					Scanned         int `json:"chunks_scanned"`
					OrphanDamage    int `json:"orphan_damage"`
					ReachableDamage int `json:"reachable_damage"`
				} `json:"summary"`
			} `json:"details"`
		} `json:"error"`
	}
	var envelope scrubErrorEnvelope
	if err := json.Unmarshal(stderr.Bytes(), &envelope); err != nil {
		t.Fatalf("invalid JSON %q: %v", &stderr, err)
	}
	details := envelope.Error.Details
	if envelope.Schema != "strata.v1" || envelope.OK || envelope.Error.Code != "corruption" || !details.AllChunks ||
		details.Counts.Scanned != 1 || details.Counts.OrphanDamage != 1 || details.Counts.ReachableDamage != 0 ||
		len(details.Issues) != 1 || details.Issues[0].Kind != "corrupted_chunk" || details.Issues[0].Reachability != "orphan" ||
		details.Issues[0].ManifestCID != "" || details.Issues[0].ChunkCID == "" {
		t.Fatalf("unexpected orphan damage report: %s", &stderr)
	}
	if saved, err := os.ReadFile(path); err != nil || !bytes.Equal(saved, stderr.Bytes()) {
		t.Fatalf("saved report differs from stderr: %q, %v", saved, err)
	}

	for _, tc := range []struct {
		name string
		json bool
	}{
		{name: "JSON report save failure", json: true},
		{name: "text report save failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, "missing", "scrub.json")
			var stdout, stderr bytes.Buffer
			cmd := NewRootCommand()
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SetArgs([]string{"--config", config, fmt.Sprintf("--json=%t", tc.json), "scrub", "--all-chunks", "--report", path})
			err := cmd.Execute()
			if ExitCode(err) != ExitIO || !errors.Is(err, os.ErrNotExist) || IsJSONError(err) != tc.json {
				t.Fatalf("exit=%d, err=%v, stdout=%q, stderr=%q", ExitCode(err), err, &stdout, &stderr)
			}
			if tc.json {
				var failed scrubErrorEnvelope
				if err := json.Unmarshal(stderr.Bytes(), &failed); err != nil {
					t.Fatalf("invalid JSON %q: %v", &stderr, err)
				}
				if stdout.Len() != 0 || failed.Schema != "strata.v1" || failed.OK || failed.Error.Code != "io" ||
					!failed.Error.Details.AllChunks || failed.Error.Details.Counts != details.Counts ||
					len(failed.Error.Details.Issues) != 1 || failed.Error.Details.Issues[0] != details.Issues[0] {
					t.Fatalf("report save failure lost diagnostics: stdout=%q, stderr=%q", &stdout, &stderr)
				}
			} else if !strings.Contains(stdout.String(), "kind=corrupted_chunk") ||
				!strings.Contains(stdout.String(), "issues=1 scanned=1") || !strings.Contains(stdout.String(), "orphan_damage=1") {
				t.Fatalf("report save failure lost text diagnostics: %q", &stdout)
			}
		})
	}

	if got := executeCommand(t, "--config", config, "gc", "--dry-run"); !strings.Contains(got, "scanned=1 deleted=1") {
		t.Fatalf("orphan should remain eligible for GC: %q", got)
	}

	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd = newRootCommand(&application{closeRepositoryFunc: func(repo *repository.Repository) error {
		cancel()
		return repo.Close()
	}})
	stdout.Reset()
	stderr.Reset()
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	canceledPath := filepath.Join(dir, "canceled.json")
	cmd.SetArgs([]string{"--config", config, "scrub", "--all-chunks", "--json", "--report", canceledPath})
	if err := cmd.ExecuteContext(canceled); ExitCode(err) != ExitCancellation || stdout.Len() != 0 {
		t.Fatalf("canceled exit=%d, stdout=%q, err=%v", ExitCode(err), &stdout, err)
	}
	if err := json.Unmarshal(stderr.Bytes(), &envelope); err != nil || envelope.Error.Code != "cancellation" || len(envelope.Error.Details.Issues) != 1 {
		t.Fatalf("unexpected cancellation report: %s (%v)", &stderr, err)
	}
	if _, err := os.Stat(canceledPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled report should not exist: %v", err)
	}
}

func TestCLI_ScrubAllChunksFinishesProgressBeforeResults(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "strata.yaml")
	executeCommand(t, "--config", config, "init")

	output, err := os.CreateTemp(dir, "scrub-output-*")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()

	command := newRootCommand(&application{terminalCheck: func(int) bool { return true }})
	command.SetOut(output)
	command.SetErr(output)
	command.SetArgs([]string{"--config", config, "scrub", "--all-chunks"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if err := output.Sync(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	results := strings.Index(string(content), "issues=0")
	if results < 0 {
		t.Fatalf("scrub summary missing from output: %q", content)
	}
	if results == 0 || content[results-1] != '\n' {
		t.Fatalf("scrub summary shares an unfinished progress line: %q", content)
	}
	if strings.Contains(string(content[results:]), "\r") {
		t.Fatalf("progress update appeared after scrub results: %q", content)
	}
}

func TestCLI_ScrubTargetAndReport(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "strata.yaml")
	executeCommand(t, "--config", config, "init")
	input := filepath.Join(dir, "healthy")
	if err := os.WriteFile(input, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	healthy := strings.TrimSpace(executeCommand(t, "--config", config, "add", input))
	insertCorruptedManifest(t, filepath.Join(dir, ".strata", "data"))
	broken := "1e20" + strings.Repeat("ff", 32)
	absent := "1e20" + strings.Repeat("aa", 32)
	for _, tc := range []struct {
		name      string
		target    string
		wantExit  int
		wantError string
		persist   bool
	}{
		{name: "healthy despite unrelated damage", target: healthy, persist: true},
		{name: "damaged target", target: broken, wantExit: ExitCorruption, wantError: "corruption", persist: true},
		{name: "absent target", target: absent, wantExit: ExitIO, wantError: "io"},
		{name: "malformed target", target: "invalid", wantExit: ExitInvalidInput, wantError: "invalid_input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "report.json")
			var stdout, stderr bytes.Buffer
			cmd := NewRootCommand()
			cmd.SetOut(&stdout)
			cmd.SetArgs([]string{"--config", config, "scrub", tc.target, "--json", "--report", path})
			err := cmd.Execute()
			if ExitCode(err) != tc.wantExit {
				t.Fatalf("scrub exit = %d, want %d: %v", ExitCode(err), tc.wantExit, err)
			}
			if err != nil {
				if stdout.Len() != 0 {
					t.Fatalf("failure wrote stdout: %q", stdout.String())
				}
				if err := WriteJSONError(&stderr, err); err != nil {
					t.Fatal(err)
				}
				var envelope struct {
					Schema string `json:"schema"`
					OK     bool   `json:"ok"`
					Error  struct {
						Code    string              `json:"code"`
						Details []map[string]string `json:"details"`
					} `json:"error"`
				}
				if err := json.Unmarshal(stderr.Bytes(), &envelope); err != nil || envelope.Schema != "strata.v1" || envelope.OK || envelope.Error.Code != tc.wantError {
					t.Fatalf("unexpected error envelope: %s (%v)", stderr.String(), err)
				}
				if tc.wantExit == ExitCorruption {
					findings := envelope.Error.Details
					if len(findings) != 1 || findings[0]["kind"] != "corrupted_manifest" || findings[0]["manifest_cid"] != broken || findings[0]["error"] == "" || len(findings[0]) != 3 {
						t.Fatalf("unexpected findings: %v", findings)
					}
				} else if len(envelope.Error.Details) != 0 {
					t.Fatalf("unexpected findings: %v", envelope.Error.Details)
				}
			} else if want := fmt.Sprintf("{\"schema\":\"strata.v1\",\"ok\":true,\"command\":\"scrub\",\"data\":{\"manifest_cid\":%q,\"issues\":[]}}\n", healthy); stdout.String() != want {
				t.Fatalf("success envelope = %q, want %q", stdout.String(), want)
			}
			got, err := os.ReadFile(path)
			if !tc.persist {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("report should not exist: %v", err)
				}
				return
			}
			if want := stdout.String() + stderr.String(); err != nil || string(got) != want {
				t.Fatalf("report = %q (%v), want %q", got, err, want)
			}
			retry := NewRootCommand()
			retry.SetArgs([]string{"--config", config, "scrub", healthy, "--report", path})
			if err := retry.Execute(); ExitCode(err) != ExitConflict {
				t.Fatalf("existing report should conflict: %v", err)
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(got, after) {
				t.Fatalf("existing report changed: %q (%v)", after, err)
			}
		})
	}
}

func insertCorruptedManifest(t *testing.T, dataDir string) {
	t.Helper()
	db, err := storage.NewBadger(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	valueCID, err := cid.ParseCID("1e20" + strings.Repeat("ff", 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Put(context.Background(), append([]byte("manifest:"), valueCID.Bytes()...), []byte("corrupt manifest")); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCLI_NoSpaceCloseSuppressesSuccess(t *testing.T) {
	for _, operation := range []string{"add", "remove", "gc", "init"} {
		t.Run(operation, func(t *testing.T) {
			directory := t.TempDir()
			configPath := filepath.Join(directory, "strata.yaml")
			input := filepath.Join(directory, "input.txt")
			if err := os.WriteFile(input, []byte("retained content"), 0o600); err != nil {
				t.Fatal(err)
			}
			executeCommand(t, "--config", configPath, "init")
			manifest := strings.TrimSpace(executeCommand(t, "--config", configPath, "add", input))
			app := &application{closeRepositoryFunc: func(n *repository.Repository) error {
				if err := n.Close(); err != nil {
					return err
				}
				return fmt.Errorf("%w: sync: %w", storage.ErrNoSpace, syscall.ENOSPC)
			}}
			command := newRootCommand(app)
			args := []string{"--config", configPath, operation}
			if operation == "add" {
				args = append(args, input)
			}
			if operation == "remove" {
				args = append(args, manifest)
			}
			command.SetArgs(args)
			var output bytes.Buffer
			command.SetOut(&output)
			err := command.Execute()
			dataDir := filepath.Join(directory, ".strata", "data")
			if !errors.Is(err, syscall.ENOSPC) || !errors.Is(err, storage.ErrNoSpace) || !strings.Contains(err.Error(), dataDir) || !strings.Contains(err.Error(), "close repository") {
				t.Fatalf("missing no-space diagnostic: %v", err)
			}
			if output.Len() != 0 {
				t.Fatalf("success output before close: %q", output.String())
			}
			listed := executeCommand(t, "--config", configPath, "list")
			if operation != "remove" && !strings.Contains(listed, manifest) {
				t.Fatalf("committed file missing: %q", listed)
			}
			if output := executeCommand(t, "--config", configPath, "scrub"); output != "issues=0\n" {
				t.Fatalf("scrub: %q", output)
			}
		})
	}
}

func TestCLI_QuietPreservesCommandResults(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")
	input := filepath.Join(dir, "input.bin")
	if err := os.WriteFile(input, []byte("result remains available"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := executeCommand(t, "--config", configPath, "--quiet", "add", input)
	if _, err := cid.ParseCID(strings.TrimSpace(output)); err != nil {
		t.Fatalf("quiet suppressed or corrupted the add result: %q (%v)", output, err)
	}
	output = executeCommand(t, "--config", configPath, "--no-progress", "add", input)
	if _, err := cid.ParseCID(strings.TrimSpace(output)); err != nil {
		t.Fatalf("no-progress suppressed or corrupted the add result: %q (%v)", output, err)
	}
	jsonOutput := executeCommand(t, "--config", configPath, "--quiet", "--json", "gc", "--dry-run")
	if !strings.Contains(jsonOutput, `"command":"gc"`) {
		t.Fatalf("quiet suppressed JSON result: %q", jsonOutput)
	}
}

func TestCLI_GCReclaimsDiskSpace(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")
	input := filepath.Join(dir, "input.bin")
	data := make([]byte, 4<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(input, data, 0o600); err != nil {
		t.Fatal(err)
	}
	manifestCID := strings.TrimSpace(executeCommand(t, "--config", configPath, "add", input))
	executeCommand(t, "--config", configPath, "remove", manifestCID)

	type gcEnvelope struct {
		OK   bool `json:"ok"`
		Data struct {
			ChunksDeleted int  `json:"chunks_deleted"`
			DryRun        bool `json:"dry_run"`
			Space         *struct {
				Before    int64 `json:"physical_bytes_before"`
				After     int64 `json:"physical_bytes_after"`
				Reclaimed int64 `json:"reclaimed_bytes"`
			} `json:"space"`
		} `json:"data"`
	}
	var dry gcEnvelope
	if err := json.Unmarshal([]byte(executeCommand(t, "--config", configPath, "--json", "gc", "--dry-run")), &dry); err != nil {
		t.Fatal(err)
	}
	if !dry.OK || !dry.Data.DryRun || dry.Data.ChunksDeleted == 0 || dry.Data.Space != nil {
		t.Fatalf("dry-run must not reclaim space: %+v", dry)
	}
	var actual gcEnvelope
	if err := json.Unmarshal([]byte(executeCommand(t, "--config", configPath, "--json", "gc")), &actual); err != nil {
		t.Fatal(err)
	}
	space := actual.Data.Space
	if !actual.OK || actual.Data.ChunksDeleted != dry.Data.ChunksDeleted || space == nil ||
		space.Reclaimed < 2<<20 || space.Reclaimed != space.Before-space.After {
		t.Fatalf("gc did not reclaim removed content: %+v space=%+v", actual, space)
	}
	if got := executeCommand(t, "--config", configPath, "gc"); !strings.Contains(got, "deleted=0 reclaimed_bytes=") {
		t.Fatalf("text gc output lacks reclaimed bytes: %q", got)
	}
}

func TestCLI_RetainsOperationAndCloseErrors(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "strata.yaml")
	executeCommand(t, "--config", configPath, "init")
	primary := errors.New("operation failed")
	app := &application{configPath: configPath, closeRepositoryFunc: func(n *repository.Repository) error {
		if err := n.Close(); err != nil {
			return err
		}
		return syscall.ENOSPC
	}}
	err := app.withRepository(context.Background(), func(*repository.Repository) error { return primary })
	if !errors.Is(err, primary) || !errors.Is(err, syscall.ENOSPC) || errors.Is(err, storage.ErrNoSpace) {
		t.Fatalf("lost operation/close cause: %v", err)
	}
	if !strings.HasPrefix(err.Error(), primary.Error()) {
		t.Fatalf("primary error reordered: %v", err)
	}
	executeCommand(t, "--config", configPath, "list")
}

func TestWriteDestination_NoSpacePreservesExistingFile(t *testing.T) {
	directory := t.TempDir()
	destination := filepath.Join(directory, "output.txt")
	original := []byte("existing destination")
	if err := os.WriteFile(destination, original, 0o600); err != nil {
		t.Fatal(err)
	}
	err := writeDestination(destination, io.MultiReader(strings.NewReader("partial data"), noSpaceReader{}))
	if !errors.Is(err, syscall.ENOSPC) || errors.Is(err, storage.ErrNoSpace) || !strings.Contains(err.Error(), destination) {
		t.Fatalf("write error: %v", err)
	}
	actual, err := os.ReadFile(destination)
	if err != nil || !bytes.Equal(actual, original) {
		t.Fatalf("destination changed: %q, %v", actual, err)
	}
	files, err := os.ReadDir(directory)
	if err != nil || len(files) != 1 {
		t.Fatalf("temporary file leaked: %v, %v", files, err)
	}
}

type noSpaceReader struct{}

func (noSpaceReader) Read([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestCLI_InspectAndSimilarity(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "strata.yaml")
	inputs := filepath.Join(dir, "inputs")
	if err := os.Mkdir(inputs, 0o700); err != nil {
		t.Fatal(err)
	}
	executeCommand(t, "--config", configPath, "init")
	add := func(parent, name, content string) string {
		t.Helper()
		path := filepath.Join(parent, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(executeCommand(t, "--config", configPath, "add", path))
	}
	first := add(dir, "first.bin", "identical")
	add(dir, "second.bin", "identical")

	if output := executeCommand(t, "--config", configPath, "inspect"); !strings.Contains(output, "Strata Storage Report") || !strings.Contains(output, "2.00x") || !strings.Contains(output, "Most Deduplicated Objects:") {
		t.Fatalf("unexpected inspect output: %q", output)
	}
	output := executeCommand(t, "--config", configPath, "--json", "similarity", "first.bin", "second.bin")
	var result struct {
		Command string `json:"command"`
		Data    struct {
			CID     string  `json:"cid_a"`
			Percent float64 `json:"shared_content_percent"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil || result.Command != "similarity" || result.Data.CID != first || result.Data.Percent != 100 {
		t.Fatalf("unexpected similarity output: %s (%v)", output, err)
	}

	add(inputs, "first.bin", "different")
	command := NewRootCommand()
	var stdout bytes.Buffer
	command.SetOut(&stdout)
	command.SetArgs([]string{"--config", configPath, "similarity", "first.bin", "second.bin"})
	if err := command.Execute(); ExitCode(err) != ExitConflict || stdout.Len() != 0 {
		t.Fatalf("ambiguous name: %v, stdout=%q", err, stdout.String())
	}
	if output := executeCommand(t, "--config", configPath, "similarity", first, "second.bin"); !strings.Contains(output, "100.0%") {
		t.Fatalf("CID did not disambiguate the name: %q", output)
	}
}

func TestManifestDestination_UsesOnlySafeBaseNames(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "restored")
	for _, tc := range []struct {
		name        string
		directory   string
		filename    string
		want        string
		wantInvalid bool
	}{
		{name: "default directory", directory: ".", filename: "report.csv", want: filepath.Join(".", "report.csv")},
		{name: "selected directory", filename: "report.csv", want: filepath.Join(directory, "report.csv"), directory: directory},
		{name: "parent traversal", directory: ".", filename: "../escape.txt", wantInvalid: true},
		{name: "nested path", directory: ".", filename: "nested/escape.txt", wantInvalid: true},
		{name: "absolute path", directory: ".", filename: filepath.Join(string(filepath.Separator), "escape.txt"), wantInvalid: true},
		{name: "windows separator", directory: ".", filename: `nested\escape.txt`, wantInvalid: true},
		{name: "dot", directory: ".", filename: ".", wantInvalid: true},
		{name: "dot dot", directory: ".", filename: "..", wantInvalid: true},
		{name: "NUL", directory: ".", filename: "bad\x00name", wantInvalid: true},
		{name: "empty directory", directory: "", filename: "report.csv", wantInvalid: true},
		{name: "empty filename", directory: ".", filename: "", wantInvalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := manifestDestination(tc.directory, tc.filename)
			if tc.wantInvalid {
				if !errors.Is(err, ErrInvalidInput) {
					t.Fatalf("error = %v, want invalid input", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("manifestDestination() = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestCLI_GetRejectsUnsafeManifestName(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	app := &application{configPath: configPath}
	var manifestCID cid.CID
	if err := app.withRepository(context.Background(), func(repo *repository.Repository) error {
		var err error
		manifestCID, err = repo.Store(context.Background(), "../escape.txt", strings.NewReader("content"))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	destinationDirectory := filepath.Join(dir, "restored")
	if err := os.Mkdir(destinationDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	command := NewRootCommand()
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--config", configPath, "get", manifestCID.String(), destinationDirectory})
	if err := command.Execute(); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("get error = %v, want invalid input", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unsafe manifest name wrote outside destination: %v", err)
	}
	entries, err := os.ReadDir(destinationDirectory)
	if err != nil || len(entries) != 0 {
		t.Fatalf("unsafe manifest name created destination files: %v, %v", entries, err)
	}
}

func TestCLI_GetOutputFlagCannotBeCombinedWithDirectory(t *testing.T) {
	command := NewRootCommand()
	command.SetArgs([]string{"get", "manifest-cid", "./restored", "--output", "./renamed.txt"})
	if err := command.Execute(); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("get error = %v, want invalid input", err)
	}
}

func TestCLI_OperationLog(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "strata.yaml")
	backupBase := filepath.Join(dir, "private-backup")
	backupPath := backupBase + ".backup.strata"
	restored := filepath.Join(dir, "private-restore")
	executeCommand(t, "--config", configPath, "init")

	var stdout, stderr bytes.Buffer
	app := &application{}
	// Use a known time floor inside the GC command without relying on its runtime.
	app.closeRepositoryFunc = func(repo *repository.Repository) error {
		if !strings.Contains(stderr.String(), `"msg":"operation_start"`) {
			t.Error("operation start was not logged before repository close")
		}
		time.Sleep(5 * time.Millisecond)
		return repo.Close()
	}

	for _, tc := range []struct {
		name      string
		args      []string
		wantErr   error
		category  ErrorCategory
		successes uint64
		failures  uint64
		minMS     int64
	}{
		{name: "gc dry run", args: []string{"gc", "--dry-run"}, successes: 1, minMS: 5},
		{name: "scrub", args: []string{"scrub", "--all-chunks"}, successes: 1},
		{name: "backup", args: []string{"backup", backupBase}, successes: 1},
		{name: "restore", args: []string{"restore", backupPath, restored}, successes: 1},
		{name: "failed backup", args: []string{"backup", backupBase}, wantErr: ErrConflict, category: CategoryConflict, successes: 1, failures: 1},
		{name: "failed gc", args: []string{"gc", "--config", filepath.Join(dir, "secret-missing.yaml")}, wantErr: os.ErrNotExist, category: CategoryIO, successes: 1, failures: 1},
		{name: "failed restore", args: []string{"restore", filepath.Join(dir, "secret-missing.backup.strata"), restored}, wantErr: os.ErrNotExist, category: CategoryIO, successes: 1, failures: 1},
		{name: "failed scrub", args: []string{"scrub", "secret-invalid-cid"}, wantErr: ErrInvalidInput, category: CategoryInvalidInput, successes: 1, failures: 1},
		{name: "second gc", args: []string{"gc", "--dry-run"}, successes: 2, failures: 1, minMS: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout.Reset()
			stderr.Reset()
			command := newRootCommand(app)
			command.SetOut(&stdout)
			command.SetErr(&stderr)
			command.SetArgs(append([]string{"--json", "--operation-log", "--config", configPath}, tc.args...))
			err := command.Execute()
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("command error = %v, want %v", err, tc.wantErr)
			}
			wantResult := "success"
			if tc.wantErr != nil {
				wantResult = "failure"
				if stdout.Len() != 0 {
					t.Fatalf("failed operation wrote stdout: %s", &stdout)
				}
			} else {
				var result ResultEnvelope
				if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || !result.OK || result.Command != tc.args[0] {
					t.Fatalf("invalid command output: %s (%v)", &stdout, err)
				}
			}

			if strings.Contains(stderr.String(), dir) || strings.Contains(stderr.String(), "secret-") || strings.Contains(stderr.String(), "private-") {
				t.Fatalf("operation logs exposed private data: %s", &stderr)
			}
			type record struct {
				Time      time.Time      `json:"time"`
				Message   string         `json:"msg"`
				Operation string         `json:"operation"`
				Duration  *int64         `json:"duration_ms"`
				Result    string         `json:"result"`
				Error     *ErrorCategory `json:"error"`
				Successes *uint64        `json:"success_count"`
				Failures  *uint64        `json:"failure_count"`
			}
			lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
			if len(lines) != 2 {
				t.Fatalf("want two log lines, got %q", lines)
			}
			var start, complete record
			if err := json.Unmarshal([]byte(lines[0]), &start); err != nil || start.Message != "operation_start" || start.Operation != tc.args[0] || start.Time.IsZero() {
				t.Fatalf("invalid start record: %s (%v)", lines[0], err)
			}
			if err := json.Unmarshal([]byte(lines[1]), &complete); err != nil || complete.Message != "operation_complete" || complete.Operation != tc.args[0] || complete.Time.IsZero() || complete.Result != wantResult ||
				complete.Duration == nil || *complete.Duration < tc.minMS || complete.Successes == nil || *complete.Successes != tc.successes || complete.Failures == nil || *complete.Failures != tc.failures {
				t.Fatalf("unexpected completion record: %s (%v)", lines[1], err)
			}
			if (tc.wantErr == nil && complete.Error != nil) || (tc.wantErr != nil && (complete.Error == nil || *complete.Error != tc.category)) {
				t.Fatalf("unexpected error field: %s", lines[1])
			}
		})
	}
}

func TestCLI_OperationLogReportsStorageWarnings(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "strata.yaml")
	executeCommand(t, "--config", configPath, "init")
	app := &application{}
	app.closeRepositoryFunc = func(repo *repository.Repository) error {
		app.recordStorageWarning("While compacting level 0: %v")
		app.recordStorageWarning("While compacting level 0: %v")
		return repo.Close()
	}
	command := newRootCommand(app)
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--config", configPath, "--operation-log", "gc", "--dry-run"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if want := `"msg":"storage_warning","operation":"gc","event":"While compacting level 0: %v","count":2}`; !strings.Contains(stderr.String(), want) {
		t.Fatalf("operation log = %s, want %s", &stderr, want)
	}
}

func TestCLIWorkflow(t *testing.T) {
	temporaryDir := t.TempDir()
	configPath := filepath.Join(temporaryDir, "strata.yaml")
	inputPath := filepath.Join(temporaryDir, "hello.txt")
	content := []byte("content stored by strata")
	if err := os.WriteFile(inputPath, content, 0o600); err != nil {
		t.Fatalf("write input: %v", err)
	}

	initOutput := executeCommand(t, "--config", configPath, "init")
	if !strings.Contains(initOutput, "initialized repository") {
		t.Fatalf("init output = %q", initOutput)
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("config file was not created: %v", err)
	}
	generatedConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read generated config: %v", err)
	}
	if strings.Contains(string(generatedConfig), "chunk_size") {
		t.Fatalf("operational config contains persisted chunking: %s", generatedConfig)
	}

	manifestCID := strings.TrimSpace(executeCommand(t, "--config", configPath, "add", inputPath))
	if len(manifestCID) != 68 {
		t.Fatalf("add returned invalid CID %q", manifestCID)
	}

	listOutput := executeCommand(t, "--config", configPath, "list")
	if !strings.Contains(listOutput, manifestCID) || !strings.Contains(listOutput, "24 B") || !strings.Contains(listOutput, "hello.txt") {
		t.Fatalf("list output = %q", listOutput)
	}

	destinationDirectory := filepath.Join(temporaryDir, "restored")
	if err := os.Mkdir(destinationDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	executeCommand(t, "--config", configPath, "get", manifestCID, destinationDirectory)
	retrieved, err := os.ReadFile(filepath.Join(destinationDirectory, "hello.txt"))
	if err != nil {
		t.Fatalf("read manifest-named destination: %v", err)
	}
	if !bytes.Equal(retrieved, content) {
		t.Fatalf("retrieved content = %q, want %q", retrieved, content)
	}
	outputPath := filepath.Join(temporaryDir, "renamed.txt")
	executeCommand(t, "--config", configPath, "get", manifestCID, "--output", outputPath)
	retrieved, err = os.ReadFile(outputPath)
	if err != nil || !bytes.Equal(retrieved, content) {
		t.Fatalf("read explicit output path: content=%q, err=%v", retrieved, err)
	}
	defaultDirectory := filepath.Join(temporaryDir, "current-directory")
	if err := os.Mkdir(defaultDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	func() {
		previousDirectory, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(defaultDirectory); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.Chdir(previousDirectory); err != nil {
				t.Errorf("restore working directory: %v", err)
			}
		}()
		executeCommand(t, "--config", configPath, "get", manifestCID)
	}()
	retrieved, err = os.ReadFile(filepath.Join(defaultDirectory, "hello.txt"))
	if err != nil || !bytes.Equal(retrieved, content) {
		t.Fatalf("read default current-directory output: content=%q, err=%v", retrieved, err)
	}

	executeCommand(t, "--config", configPath, "remove", manifestCID)
	if output := executeCommand(t, "--config", configPath, "list"); strings.Contains(output, manifestCID) {
		t.Fatalf("removed CID remains in list: %q", output)
	}
	gcOutput := executeCommand(t, "--config", configPath, "gc", "--dry-run")
	if !strings.Contains(gcOutput, "deleted=1") || !strings.Contains(gcOutput, "dry_run=true") {
		t.Fatalf("gc output = %q", gcOutput)
	}
	if output := executeCommand(t, "--config", configPath, "scrub"); output != "issues=0\n" {
		t.Fatalf("scrub output = %q", output)
	}
}

func TestInitUsesChunkingEnvironmentOverrides(t *testing.T) {
	t.Setenv("STRATA_MIN_CHUNK_SIZE", "524288")
	t.Setenv("STRATA_NORMAL_CHUNK_SIZE", "2097152")
	t.Setenv("STRATA_MAX_CHUNK_SIZE", "4194304")
	temporaryDir := t.TempDir()
	configPath := filepath.Join(temporaryDir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init", "--normal-chunk-size", "1048576")

	db, err := storage.NewBadger(filepath.Join(temporaryDir, ".strata", "data"))
	if err != nil {
		t.Fatalf("open repository: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := metadata.NewStore(db)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	stored, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("Load metadata: %v", err)
	}
	if stored.Chunking.MinSize != 524288 || stored.Chunking.NormalSize != 1048576 || stored.Chunking.MaxSize != 4194304 {
		t.Fatalf("persisted chunking = %+v", stored.Chunking)
	}
}

func TestRepeatedInitReportsIncompatibleChunking(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	command := NewRootCommand()
	command.SetArgs([]string{"--config", configPath, "init", "--normal-chunk-size", "2097152"})
	err := command.Execute()
	if !errors.Is(err, metadata.ErrIncompatibleRepository) {
		t.Fatalf("repeated init returned %v, want ErrIncompatibleRepository", err)
	}
	if !strings.Contains(err.Error(), "chunking:") || !strings.Contains(err.Error(), "requested=") {
		t.Fatalf("repeated init error does not identify incompatible values: %v", err)
	}
}

func TestAddDoesNotCreateUninitializedRepository(t *testing.T) {
	for _, tc := range []struct {
		name             string
		createEmpty      bool
		createMetadataDB bool
	}{
		{name: "missing directory"},
		{name: "empty directory", createEmpty: true},
		{name: "database without repository metadata", createMetadataDB: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "strata.yaml")
			dataDir := filepath.Join(dir, ".strata", "data")
			if err := os.WriteFile(configPath, []byte("data_dir: .strata/data\nhash_algorithm: blake3\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.createEmpty {
				if err := os.MkdirAll(dataDir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.createMetadataDB {
				db, err := storage.NewBadger(dataDir)
				if err != nil {
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			input := filepath.Join(dir, "input")
			if err := os.WriteFile(input, []byte("content"), 0o600); err != nil {
				t.Fatal(err)
			}

			command := NewRootCommand()
			command.SetArgs([]string{"--config", configPath, "add", input})
			err := command.Execute()
			if !errors.Is(err, metadata.ErrRepositoryMetadataMissing) {
				t.Fatalf("add error = %v, want repository metadata missing", err)
			}
			if want := "open repository: repository metadata missing: run `strata init` first"; err.Error() != want {
				t.Fatalf("add error = %q, want %q", err, want)
			}
			entries, err := os.ReadDir(dataDir)
			if tc.createEmpty {
				if err != nil || len(entries) != 0 {
					t.Fatalf("add changed empty repository directory: entries=%v, err=%v", entries, err)
				}
			} else if tc.createMetadataDB {
				if err != nil || len(entries) == 0 {
					t.Fatalf("repository database disappeared: entries=%v, err=%v", entries, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("add created repository directory: entries=%v, err=%v", entries, err)
			}
		})
	}
}

func executeCommand(t *testing.T, args ...string) string {
	t.Helper()
	command := NewRootCommand()
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetErr(&output)
	command.SetArgs(args)
	if err := command.Execute(); err != nil {
		t.Fatalf("strata %s: %v\noutput: %s", strings.Join(args, " "), err, output.String())
	}
	return output.String()
}
