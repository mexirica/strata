package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/mexirica/strata/internal/repository"
	"github.com/mexirica/strata/internal/storage"
)

func repositoryFiles(t *testing.T, directory string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte)
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = data
	}
	return files
}

func TestCLI_Info_ReadOnlyAndJSON(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")
	dataDir := filepath.Join(dir, ".strata", "data")
	before := repositoryFiles(t, dataDir)
	output := executeCommand(t, "--config", configPath, "info", "--json")
	var envelope struct {
		Schema  string                `json:"schema"`
		OK      bool                  `json:"ok"`
		Command string                `json:"command"`
		Data    repository.InfoReport `json:"data"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != "strata.v1" || !envelope.OK || envelope.Command != "info" || envelope.Data.PhysicalBytes <= 0 || envelope.Data.AvailableBytes <= 0 || envelope.Data.CreatedAt.IsZero() {
		t.Fatalf("info output: %s", output)
	}
	// Normalize only the machine/environment-dependent values for the golden.
	var golden map[string]any
	if err := json.Unmarshal([]byte(output), &golden); err != nil {
		t.Fatal(err)
	}
	data := golden["data"].(map[string]any)
	data["created_at"] = "2026-09-24T12:00:00Z"
	data["physical_bytes"] = 4096
	data["available_bytes"] = 8192
	data["config"].(map[string]any)["data_dir"] = "data"
	normalized, err := json.Marshal(golden)
	if err != nil {
		t.Fatal(err)
	}
	assertJSONGolden(t, "success_info.json", normalized)
	plain := executeCommand(t, "--config", configPath, "info")
	for _, field := range []string{"Manifests: 0", "Chunks: 0", "Logical Bytes: 0 B", "Unique Bytes: 0 B", "Deduplication Ratio: n/a", "Latest GC: unavailable", "Latest Scrub: unavailable", "Latest Backup Stream: unavailable"} {
		if !strings.Contains(plain, field) {
			t.Fatalf("missing %q in %s", field, plain)
		}
	}
	if after := repositoryFiles(t, dataDir); !reflect.DeepEqual(before, after) {
		t.Fatal("info rewrote repository files")
	}
	for _, name := range []string{"first", "second"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("contents"), 0o600); err != nil {
			t.Fatal(err)
		}
		executeCommand(t, "--config", configPath, "add", path)
	}
	before = repositoryFiles(t, dataDir)
	populated := executeCommand(t, "--config", configPath, "info", "--json")
	if err := json.Unmarshal([]byte(populated), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.ManifestCount != 2 || envelope.Data.ChunkCount != 1 || envelope.Data.LogicalBytes != 16 || envelope.Data.UniqueBytes != 8 || envelope.Data.DeduplicationRatio == nil || *envelope.Data.DeduplicationRatio != 2 {
		t.Fatalf("populated statistics: %s", populated)
	}
	if after := repositoryFiles(t, dataDir); !reflect.DeepEqual(before, after) {
		t.Fatal("info rewrote populated repository files")
	}
	executeCommand(t, "--config", configPath, "gc")
	executeCommand(t, "--config", configPath, "scrub")
	executeCommand(t, "--config", configPath, "backup", filepath.Join(dir, "backup"))
	history := executeCommand(t, "--config", configPath, "info", "--json")
	if err := json.Unmarshal([]byte(history), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Maintenance.GC == nil || envelope.Data.Maintenance.Scrub == nil || envelope.Data.Maintenance.Backup == nil {
		t.Fatalf("CLI maintenance history missing: %s", history)
	}
}

func TestCLI_Info_ErrorsSuppressSuccess(t *testing.T) {
	for _, tc := range []struct {
		name            string
		missing         bool
		closeFailure    bool
		corruptManifest bool
		corruptHistory  bool
		args            []string
		want            int
	}{
		{name: "missing repository", missing: true, want: ExitIO},
		{name: "unexpected argument", args: []string{"extra"}, want: ExitInvalidInput},
		{name: "close failure", closeFailure: true, want: ExitIO},
		{name: "corrupt manifest", corruptManifest: true, want: ExitCorruption},
		{name: "corrupt history", corruptHistory: true, want: ExitCorruption},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "strata.yaml")
			if tc.missing {
				if err := ensureDefaultConfig(configPath); err != nil {
					t.Fatal(err)
				}
			} else {
				executeCommand(t, "--config", configPath, "init")
			}
			dataDir := filepath.Join(filepath.Dir(configPath), ".strata", "data")
			if tc.corruptManifest {
				insertCorruptedManifest(t, dataDir)
			}
			if tc.corruptHistory {
				db, err := storage.NewBadger(dataDir)
				if err != nil {
					t.Fatal(err)
				}
				if err := db.Put(context.Background(), []byte("repository:maintenance:scrub"), []byte(`{`)); err != nil {
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			var stdout, stderr bytes.Buffer
			app := &application{closeRepositoryFunc: func(repo *repository.Repository) error {
				if stdout.Len() != 0 {
					t.Fatal("info emitted success before close")
				}
				return errors.Join(repo.Close(), syscall.EIO)
			}}
			if !tc.closeFailure {
				app.closeRepositoryFunc = nil
			}
			command := newRootCommand(app)
			command.SetOut(&stdout)
			command.SetErr(&stderr)
			command.SetArgs(append([]string{"--config", configPath, "--json", "info"}, tc.args...))
			err := command.Execute()
			if ExitCode(err) != tc.want || stdout.Len() != 0 {
				t.Fatalf("error=%v exit=%d stdout=%q", err, ExitCode(err), stdout.String())
			}
			if tc.missing {
				if _, err := os.Stat(dataDir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("info created missing repository: %v", err)
				}
			}
		})
	}
}
