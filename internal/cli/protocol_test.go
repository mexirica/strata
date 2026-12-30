package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/mexirica/strata/internal/content/cas"
	"github.com/mexirica/strata/internal/content/chunker"
	"github.com/mexirica/strata/internal/content/hasher"
	"github.com/mexirica/strata/internal/file"
	"github.com/mexirica/strata/internal/maintenance"
	"github.com/mexirica/strata/internal/repository"
	"github.com/mexirica/strata/internal/storage"
)

func TestProtocolGoldens(t *testing.T) {
	var result bytes.Buffer
	if err := WriteJSONSuccess(&result, "add", map[string]any{"cid": "b3-abc"}); err != nil {
		t.Fatal(err)
	}
	assertJSONGolden(t, "success_add.json", result.Bytes())

	var failure bytes.Buffer
	if err := WriteJSONError(&failure, ErrInvalidInput); err != nil {
		t.Fatal(err)
	}
	assertJSONGolden(t, "error_invalid_input.json", failure.Bytes())
}

func assertJSONGolden(t *testing.T, name string, actual []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var wantValue any
	var gotValue any
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(actual, &gotValue); err != nil {
		t.Fatalf("invalid JSON %q: %v", actual, err)
	}
	wantJSON, _ := json.Marshal(wantValue)
	gotJSON, _ := json.Marshal(gotValue)
	if !bytes.Equal(wantJSON, gotJSON) {
		t.Fatalf("golden %s mismatch\nwant: %s\n got: %s", name, wantJSON, gotJSON)
	}
}

func TestExitCodeClassification(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "success", want: ExitSuccess},
		{name: "invalid", err: ErrInvalidInput, want: ExitInvalidInput},
		{name: "conflict", err: ErrConflict, want: ExitConflict},
		{name: "repository already in use", err: fmt.Errorf("open: %w", repository.ErrAlreadyInUse), want: ExitConflict},
		{name: "repository shutting down", err: fmt.Errorf("open: %w", repository.ErrShuttingDown), want: ExitConflict},
		{name: "repository closed", err: fmt.Errorf("open: %w", repository.ErrClosed), want: ExitConflict},
		{name: "storage already in use", err: fmt.Errorf("open: %w", storage.ErrAlreadyInUse), want: ExitConflict},
		{name: "corrupted storage", err: fmt.Errorf("open: %w", storage.ErrCorrupted), want: ExitCorruption},
		{name: "storage write failed", err: fmt.Errorf("add: %w", storage.ErrWriteFailed), want: ExitIO},
		{name: "storage flush stalled", err: errors.Join(storage.ErrFlushStalled, nil), want: ExitIO},
		{name: "reclaim incomplete", err: fmt.Errorf("gc: %w", storage.ErrReclaimIncomplete), want: ExitIO},
		{name: "corruption", err: errors.New("corruption"), want: ExitUnknown},
		{name: "cancellation", err: context.Canceled, want: ExitCancellation},
		{name: "chunk size", err: fmt.Errorf("read: %w", file.ErrChunkSizeMismatch), want: ExitCorruption},
		{name: "manifest size", err: fmt.Errorf("read: %w", file.ErrManifestSizeMismatch), want: ExitCorruption},
		{name: "filesystem read", err: fmt.Errorf("add: %w", &os.PathError{Op: "read", Path: "input", Err: syscall.EIO}), want: ExitIO},
		{name: "filesystem link", err: &os.LinkError{Op: "link", Old: "source", New: "destination", Err: syscall.EIO}, want: ExitIO},
		{name: "filesystem syscall", err: &os.SyscallError{Syscall: "read", Err: syscall.EIO}, want: ExitIO},
		{name: "raw filesystem syscall", err: fmt.Errorf("close: %w", syscall.EIO), want: ExitIO},
		{name: "filesystem conflict priority", err: &os.PathError{Op: "open", Path: "input", Err: os.ErrExist}, want: ExitConflict},
		{name: "filesystem cancellation priority", err: &os.PathError{Op: "read", Path: "input", Err: context.Canceled}, want: ExitCancellation},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExitCode(tc.err); got != tc.want {
				t.Fatalf("ExitCode() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestProtocolInputErrors(t *testing.T) {
	t.Run("malformed YAML", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "strata.yaml")
		if err := os.WriteFile(path, []byte("data_dir: [\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := loadConfig(path)
		if err == nil || ExitCode(err) != ExitInvalidInput {
			t.Fatalf("loadConfig error = %v, exit = %d", err, ExitCode(err))
		}
	})
	t.Run("multiline checksum", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "backup.strata")
		if err := os.WriteFile(path+".sha256", []byte("first line\nsecond line\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readBackupChecksum(path)
		if err == nil || ExitCode(err) != ExitInvalidInput {
			t.Fatalf("checksum error = %v, exit = %d", err, ExitCode(err))
		}
	})
	for _, tc := range []struct {
		name   string
		config file.Config
		want   error
	}{
		{name: "file size limit", config: file.Config{MaxFileSize: 64, MaxChunks: 16, MaxNameBytes: 64}, want: file.ErrFileTooLarge},
		{name: "chunk count limit", config: file.Config{MaxFileSize: 1024, MaxChunks: 1, MaxNameBytes: 64}, want: file.ErrTooManyChunks},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := storage.NewInMemoryBadger()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			h := hasher.NewBlake3Hasher()
			chunks, err := cas.NewCAS(db, h, cas.Config{MaxObjectSize: 256})
			if err != nil {
				t.Fatal(err)
			}
			manifests, err := file.NewManifestStore(db, h, file.ManifestConfig{MaxManifestSize: 4096, MaxChunks: 16, MaxNameBytes: 64, MaxPageSize: 1000})
			if err != nil {
				t.Fatal(err)
			}
			cdc, err := chunker.NewCDC(chunker.Config{Algorithm: chunker.FastCDC, MinSize: 64, NormalSize: 128, MaxSize: 256})
			if err != nil {
				t.Fatal(err)
			}
			service, err := file.NewFileService(cdc, chunks, manifests, tc.config)
			if err != nil {
				t.Fatal(err)
			}
			_, err = service.Store(context.Background(), "input", bytes.NewReader(make([]byte, 512)))
			if !errors.Is(err, tc.want) || ExitCode(err) != ExitInvalidInput {
				t.Fatalf("Store error = %v, want %v and invalid-input exit", err, tc.want)
			}
		})
	}
}

func TestProtocolScrubPartialFindingsPreserveOperationalExit(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  int
	}{
		{cause: errors.New("backend read failed"), want: ExitUnknown},
		{cause: context.Canceled, want: ExitCancellation},
	} {
		t.Run(tc.cause.Error(), func(t *testing.T) {
			err := NewIntegrityError(tc.cause, []maintenance.ScrubIssue{{Kind: maintenance.IssueMissingChunk, Err: storage.ErrNotFound}})
			if ExitCode(err) != tc.want || !errors.Is(err, tc.cause) {
				t.Fatalf("error = %v, exit = %d, want %d", err, ExitCode(err), tc.want)
			}
			_, details := classifyError(err)
			findings, ok := details.([]scrubFinding)
			if !ok || len(findings) != 1 || findings[0].Kind != "missing_chunk" {
				t.Fatalf("missing partial finding: %+v", details)
			}
		})
	}
}

func TestProtocolRestoreIntegrityKeepsDetails(t *testing.T) {
	for _, cause := range []error{file.ErrInvalidManifest, file.ErrUnsupportedVersion, storage.ErrNotFound} {
		t.Run(cause.Error(), func(t *testing.T) {
			err := fmt.Errorf("restore: %w", &repository.RestoreIntegrityError{Issues: []maintenance.ScrubIssue{{Kind: maintenance.IssueCorruptedManifest, Err: cause}}})
			if ExitCode(err) != ExitCorruption {
				t.Fatalf("restore error misclassified: %v", err)
			}
			var output bytes.Buffer
			if err := WriteJSONError(&output, err); err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Error struct {
					Code    string              `json:"code"`
					Details []map[string]string `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(output.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.Error.Code != "corruption" || len(envelope.Error.Details) != 1 || envelope.Error.Details[0]["kind"] != "corrupted_manifest" || envelope.Error.Details[0]["error"] != cause.Error() {
				t.Fatalf("lost integrity details: %s", output.String())
			}
		})
	}
}

func TestProtocolFilesystemErrors(t *testing.T) {
	for _, operation := range []string{"read directory", "non-directory parent"} {
		t.Run(operation, func(t *testing.T) {
			dir := t.TempDir()
			var err error
			if operation == "read directory" {
				_, err = os.ReadFile(dir)
			} else {
				path := filepath.Join(dir, "file")
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				_, err = os.ReadFile(filepath.Join(path, "child"))
			}
			if err == nil || ExitCode(fmt.Errorf("read input: %w", err)) != ExitIO {
				t.Fatalf("filesystem error = %v, exit = %d", err, ExitCode(err))
			}
		})
	}
}

func TestJSONListStaging(t *testing.T) {
	for _, tc := range []struct {
		name       string
		count      int
		closeError bool
		corrupt    bool
		stageError bool
	}{
		{name: "empty"},
		{name: "multiple pages", count: 1001},
		{name: "close failure", count: 1001, closeError: true},
		{name: "late listing failure", count: 1001, corrupt: true},
		{name: "staging failure", stageError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "strata.yaml")
			executeCommand(t, "--config", configPath, "init")
			stagingDir := t.TempDir()
			t.Setenv("TMPDIR", stagingDir)
			app := &application{configPath: configPath}
			wantNames := make(map[string]bool, tc.count)
			if err := app.withRepository(context.Background(), func(repo *repository.Repository) error {
				for i := 0; i < tc.count; i++ {
					name := fmt.Sprintf("file-%04d-<>&\"", i)
					wantNames[name] = true
					if _, err := repo.Store(context.Background(), name, strings.NewReader("")); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if tc.corrupt {
				insertCorruptedManifest(t, filepath.Join(filepath.Dir(configPath), ".strata", "data"))
			}
			var stdout bytes.Buffer
			closed := false
			app.closeRepositoryFunc = func(repo *repository.Repository) error {
				if stdout.Len() != 0 {
					t.Errorf("stdout emitted before repository close: %q", stdout.String())
				}
				closed = true
				if err := repo.Close(); err != nil {
					return err
				}
				if tc.closeError {
					return syscall.EIO
				}
				return nil
			}
			command := newRootCommand(app)
			command.SetOut(&stdout)
			command.SetArgs([]string{"--config", configPath, "--json", "list"})
			if tc.stageError {
				t.Setenv("TMPDIR", filepath.Join(stagingDir, "missing"))
			}
			err := command.Execute()
			if !closed && !tc.stageError {
				t.Fatal("repository was not closed")
			}
			if tc.closeError || tc.corrupt || tc.stageError {
				if err == nil || stdout.Len() != 0 {
					t.Fatalf("failure returned success output: %v, %q", err, stdout.String())
				}
				wantExit := ExitIO
				if tc.corrupt {
					wantExit = ExitCorruption
				}
				if ExitCode(err) != wantExit {
					t.Fatalf("listing error = %v, exit = %d, want %d", err, ExitCode(err), wantExit)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				var result struct {
					Schema  string `json:"schema"`
					OK      bool   `json:"ok"`
					Command string `json:"command"`
					Data    struct {
						Items []struct {
							CID  string `json:"cid"`
							Size int64  `json:"size"`
							Name string `json:"name"`
						} `json:"items"`
					} `json:"data"`
				}
				decoder := json.NewDecoder(&stdout)
				if err := decoder.Decode(&result); err != nil {
					t.Fatal(err)
				}
				if result.Schema != "strata.v1" || !result.OK || result.Command != "list" || result.Data.Items == nil || len(result.Data.Items) != tc.count {
					t.Fatalf("invalid listing envelope: %+v", result)
				}
				previous := ""
				for _, item := range result.Data.Items {
					if !wantNames[item.Name] || item.Size != 0 || item.CID <= previous {
						t.Fatalf("invalid or duplicate listing item: %+v", item)
					}
					delete(wantNames, item.Name)
					previous = item.CID
				}
				var extra any
				if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
					t.Fatalf("extra stdout after envelope: %v", err)
				}
			}
			entries, err := os.ReadDir(stagingDir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("listing temporary files leaked: %v, %v", entries, err)
			}
		})
	}
}

func TestJSONCommandOutputIsOnStdout(t *testing.T) {
	app := &application{}
	command := newRootCommand(app)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--json", "list", "unexpected"})

	err := command.Execute()
	if err == nil {
		t.Fatal("expected invalid arguments error")
	}
	if stdout.Len() != 0 {
		t.Fatalf("unexpected stdout: %q", stdout.String())
	}
	if !strings.Contains(err.Error(), "invalid input") {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := ExitCode(err); got != ExitInvalidInput {
		t.Fatalf("ExitCode() = %d, want %d", got, ExitInvalidInput)
	}
}
