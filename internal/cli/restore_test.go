package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/repository"
)

func TestCLIRestore_BackupReopenAndRetrieve(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	inputPath := filepath.Join(tempDir, "input.bin")
	content := bytes.Repeat([]byte("restored"), 256)
	if err := os.WriteFile(inputPath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := strings.TrimSpace(executeCommand(t, "--config", configPath, "add", inputPath))

	backupBase := filepath.Join(tempDir, "repository")
	backupPath := getBackupDestination(backupBase)
	executeCommand(t, "--config", configPath, "backup", backupBase)

	restoredDir := filepath.Join(tempDir, "restored")
	executeCommand(t, "--config", configPath, "restore", backupPath, restoredDir)

	manifestCID, err := cid.ParseCID(manifest)
	if err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	repo, err := repository.Open(context.Background(), repository.Config{
		DataDir:                  restoredDir,
		HashAlgorithm:            cid.AlgBlake3,
		MaxFileSize:              10 * 1024 * 1024 * 1024,
		MaxChunks:                40960,
		MaxNameBytes:             4096,
		MaxConcurrentIngestions:  4,
		MaxConcurrentMaintenance: 1,
	})
	if err != nil {
		t.Fatalf("open restored repository: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	reader, _, err := repo.Retrieve(context.Background(), manifestCID)
	if err != nil {
		t.Fatalf("retrieve from restored repository: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	retrieved, readErr := io.ReadAll(reader)
	if readErr != nil {
		t.Fatalf("read restored file: %v", readErr)
	}
	if !bytes.Equal(retrieved, content) {
		t.Fatalf("restored content differs: got %d bytes, want %d", len(retrieved), len(content))
	}
}

func TestCLIRestoreAcceptsSpacedBackupNames(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	inputPath := filepath.Join(tempDir, "input.bin")
	if err := os.WriteFile(inputPath, bytes.Repeat([]byte("spaced"), 128), 0o600); err != nil {
		t.Fatal(err)
	}
	executeCommand(t, "--config", configPath, "add", inputPath)

	backupBase := filepath.Join(tempDir, "daily copy")
	backupPath := getBackupDestination(backupBase)
	executeCommand(t, "--config", configPath, "backup", backupBase)

	restoredDir := filepath.Join(tempDir, "restored")
	executeCommand(t, "--config", configPath, "restore", backupPath, restoredDir)
}

func TestCLIRestoreRejectsChecksumMismatch(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	backupBase := filepath.Join(tempDir, "repository")
	backupPath := getBackupDestination(backupBase)
	executeCommand(t, "--config", configPath, "backup", backupBase)

	data, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	data[0] ^= 0xff
	if err := os.WriteFile(backupPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	restoredDir := filepath.Join(tempDir, "restored")
	command := NewRootCommand()
	command.SetArgs([]string{"--config", configPath, "restore", backupPath, restoredDir})
	err = command.Execute()
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("restore error = %v, want checksum mismatch", err)
	}
	if _, err := os.Stat(restoredDir); !os.IsNotExist(err) {
		t.Fatalf("restored destination exists after checksum failure: %v", err)
	}
}

func TestCLIRestoreRejectsTruncatedBackup(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	backupBase := filepath.Join(tempDir, "repository")
	backupPath := getBackupDestination(backupBase)
	executeCommand(t, "--config", configPath, "backup", backupBase)
	if err := os.Truncate(backupPath, 0); err != nil {
		t.Fatal(err)
	}

	restoredDir := filepath.Join(tempDir, "restored")
	command := NewRootCommand()
	command.SetArgs([]string{"--config", configPath, "restore", backupPath, restoredDir})
	err := command.Execute()
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("restore error = %v, want checksum mismatch", err)
	}
}

func TestCLIRestoreNonEmptyDestinationRequiresConfirmation(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	backupBase := filepath.Join(tempDir, "repository")
	backupPath := getBackupDestination(backupBase)
	executeCommand(t, "--config", configPath, "backup", backupBase)

	restoredDir := filepath.Join(tempDir, "restored")
	if err := os.Mkdir(restoredDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restoredDir, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	command := NewRootCommand()
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetErr(&output)
	command.SetIn(strings.NewReader("no\n"))
	command.SetArgs([]string{"--config", configPath, "restore", backupPath, restoredDir})
	err := command.Execute()
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("restore error = %v, want cancellation", err)
	}
	if _, err := os.Stat(filepath.Join(restoredDir, "keep.txt")); err != nil {
		t.Fatalf("existing destination changed: %v", err)
	}
}

func TestCLIRestoreForceReplacesNonEmptyDestination(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	backupBase := filepath.Join(tempDir, "repository")
	backupPath := getBackupDestination(backupBase)
	executeCommand(t, "--config", configPath, "backup", backupBase)

	restoredDir := filepath.Join(tempDir, "restored")
	if err := os.Mkdir(restoredDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restoredDir, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	executeCommand(t, "--config", configPath, "restore", "--force", backupPath, restoredDir)
	if _, err := os.Stat(filepath.Join(restoredDir, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("old destination file remains: %v", err)
	}
}

func TestPublishRestoreRejectsUnauthorizedNonEmptyDestination(t *testing.T) {
	parent := t.TempDir()
	tempDir := filepath.Join(parent, "temp")
	if err := os.Mkdir(tempDir, 0o755); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(parent, "destination")
	if err := os.Mkdir(destination, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "foreign.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := publishRestore(tempDir, destination, false)
	if err == nil || !strings.Contains(err.Error(), "became non-empty") {
		t.Fatalf("publishRestore error = %v, want unauthorized non-empty destination", err)
	}
	if _, statErr := os.Stat(filepath.Join(destination, "foreign.txt")); statErr != nil {
		t.Fatalf("destination changed unexpectedly: %v", statErr)
	}
}
