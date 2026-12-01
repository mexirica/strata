package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dgraph-io/badger/v4"
)

func TestCLIBackup_EmptyRepositoryWritesMetadataOnly(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	baseDestination := filepath.Join(tempDir, "empty")
	destination := getBackupDestination(baseDestination)
	output := executeCommand(t, "--config", configPath, "backup", baseDestination)
	if !strings.HasPrefix(output, "backup="+destination+" sha256=") {
		t.Fatalf("unexpected backup output: %q", output)
	}

	sumHex, artifactName := verifyBackupChecksumFile(t, destination)
	if artifactName != filepath.Base(destination) {
		t.Fatalf("checksum file points to %q, want %q", artifactName, filepath.Base(destination))
	}

	report := loadBackupReport(t, destination)
	if !report.hasMetadata {
		t.Fatal("backup missing repository metadata")
	}
	if report.chunkCount != 0 {
		t.Fatalf("empty repository backup has %d chunks", report.chunkCount)
	}
	if report.manifestCount != 0 {
		t.Fatalf("empty repository backup has %d manifests", report.manifestCount)
	}
	if sumHex == "" {
		t.Fatal("empty checksum hash")
	}
}

func TestCLIBackup_PopulatedRepositoryIncludesManifestsAndChunks(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	inputPath := filepath.Join(tempDir, "input.bin")
	if err := os.WriteFile(inputPath, bytes.Repeat([]byte("strata"), 256), 0o600); err != nil {
		t.Fatalf("write input: %v", err)
	}
	executeCommand(t, "--config", configPath, "add", inputPath)

	baseDestination := filepath.Join(tempDir, "populated")
	destination := getBackupDestination(baseDestination)
	executeCommand(t, "--config", configPath, "backup", baseDestination)

	verifyBackupChecksumFile(t, destination)
	report := loadBackupReport(t, destination)
	if !report.hasMetadata {
		t.Fatal("backup missing repository metadata")
	}
	if report.chunkCount == 0 {
		t.Fatal("backup missing chunk keys")
	}
	if report.manifestCount == 0 {
		t.Fatal("backup missing manifest keys")
	}
}

func TestCLIBackup_CanceledContextDoesNotPublishArtifacts(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "strata.yaml")
	executeCommand(t, "--config", configPath, "init")

	baseDestination := filepath.Join(tempDir, "cancelled")
	destination := getBackupDestination(baseDestination)
	command := NewRootCommand()
	command.SetArgs([]string{"--config", configPath, "backup", baseDestination})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := command.ExecuteContext(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("backup error = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup artifact exists after cancellation: %v", err)
	}
	if _, err := os.Stat(destination + ".sha256"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checksum artifact exists after cancellation: %v", err)
	}
}

func TestPublishBackupFiles_DoesNotReplaceExistingFiles(t *testing.T) {
	t.Run("existing backup", func(t *testing.T) {
		tempDir := t.TempDir()
		backupTemp := filepath.Join(tempDir, "backup.tmp")
		checksumTemp := filepath.Join(tempDir, "checksum.tmp")
		destination := filepath.Join(tempDir, "existing.backup.strata")
		checksumPath := destination + ".sha256"

		if err := os.WriteFile(backupTemp, []byte("new backup"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(checksumTemp, []byte("new checksum"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(destination, []byte("existing backup"), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := publishBackupFiles(backupTemp, destination, checksumTemp, checksumPath); err == nil {
			t.Fatal("publish replaced an existing backup")
		}

		got, err := os.ReadFile(destination)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "existing backup" {
			t.Fatalf("existing backup changed: %q", got)
		}
		if _, err := os.Stat(checksumPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("checksum unexpectedly published: %v", err)
		}
	})

	t.Run("existing checksum", func(t *testing.T) {
		tempDir := t.TempDir()
		backupTemp := filepath.Join(tempDir, "backup.tmp")
		checksumTemp := filepath.Join(tempDir, "checksum.tmp")
		destination := filepath.Join(tempDir, "existing.backup.strata")
		checksumPath := destination + ".sha256"

		if err := os.WriteFile(backupTemp, []byte("new backup"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(checksumTemp, []byte("new checksum"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(checksumPath, []byte("existing checksum"), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := publishBackupFiles(backupTemp, destination, checksumTemp, checksumPath); err == nil {
			t.Fatal("publish replaced an existing checksum")
		}
		if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("backup remained after checksum publication failed: %v", err)
		}
		got, err := os.ReadFile(checksumPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "existing checksum" {
			t.Fatalf("existing checksum changed: %q", got)
		}
	})
}

type backupReport struct {
	hasMetadata   bool
	chunkCount    int
	manifestCount int
}

func loadBackupReport(t *testing.T, backupPath string) backupReport {
	t.Helper()
	backupData, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}

	dbDir := filepath.Join(t.TempDir(), "loaded")
	options := badger.DefaultOptions(dbDir).WithSyncWrites(true)
	options.Logger = nil
	db, err := badger.Open(options)
	if err != nil {
		t.Fatalf("open load target: %v", err)
	}
	defer db.Close()

	if err := db.Load(bytes.NewReader(backupData), 16); err != nil {
		t.Fatalf("load backup: %v", err)
	}

	report := backupReport{}
	err = db.View(func(txn *badger.Txn) error {
		it := txn.NewIterator(badger.DefaultIteratorOptions)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			key := it.Item().Key()
			switch {
			case bytes.Equal(key, []byte("repository:metadata")):
				report.hasMetadata = true
			case bytes.HasPrefix(key, []byte("chunk:")):
				report.chunkCount++
			case bytes.HasPrefix(key, []byte("manifest:")):
				report.manifestCount++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan loaded backup: %v", err)
	}
	return report
}

func verifyBackupChecksumFile(t *testing.T, backupPath string) (string, string) {
	t.Helper()

	checksumData, err := os.ReadFile(backupPath + ".sha256")
	if err != nil {
		t.Fatalf("read checksum: %v", err)
	}
	parts := strings.Fields(string(checksumData))
	if len(parts) != 2 {
		t.Fatalf("invalid checksum format: %q", string(checksumData))
	}
	sumHex := parts[0]
	artifactName := parts[1]

	backupData, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("read backup for checksum validation: %v", err)
	}
	calculated := sha256.Sum256(backupData)
	if sumHex != hex.EncodeToString(calculated[:]) {
		t.Fatalf("checksum mismatch: file=%s calculated=%s", sumHex, hex.EncodeToString(calculated[:]))
	}

	return sumHex, artifactName
}
