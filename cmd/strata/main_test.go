package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mexirica/strata/internal/cli"
)

func TestMain_JSONInvalidInput(t *testing.T) {
	if input := os.Getenv("STRATA_TEST_JSON_INVALID"); input != "" {
		os.Args = []string{"strata", "--json", "add"}
		main()
		return
	}

	child := exec.Command(os.Args[0], "-test.run=^TestMain_JSONInvalidInput$")
	child.Env = append(os.Environ(), "STRATA_TEST_JSON_INVALID=1")
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	child.Stdout = &stdout
	child.Stderr = &stderr
	err := child.Run()
	if child.ProcessState == nil || child.ProcessState.ExitCode() != cli.ExitInvalidInput {
		t.Fatalf("exit: %v; stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("JSON invalid-input stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), `"schema":"strata.v1"`) || !strings.Contains(stderr.String(), `"code":"invalid_input"`) {
		t.Fatalf("JSON invalid-input stderr = %q", stderr.String())
	}
}

func TestMain_SecondInterruptTerminatesRestorePrompt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("signal coordination via /proc requires Linux")
	}
	if os.Getenv("STRATA_TEST_DOUBLE_INTERRUPT") == "1" {
		os.Args = []string{
			"strata",
			"--config", os.Getenv("STRATA_TEST_DOUBLE_INTERRUPT_CONFIG"),
			"restore",
			os.Getenv("STRATA_TEST_DOUBLE_INTERRUPT_BACKUP"),
			os.Getenv("STRATA_TEST_DOUBLE_INTERRUPT_DEST"),
		}
		main()
		return
	}

	directory := t.TempDir()
	configPath := filepath.Join(directory, "strata.yaml")
	runRootCommand(t, "--config", configPath, "init")
	backupBase := filepath.Join(directory, "snapshot")
	runRootCommand(t, "--config", configPath, "backup", backupBase)
	backupPath := backupBase + ".backup.strata"
	restoreDir := filepath.Join(directory, "restore")
	if err := os.MkdirAll(restoreDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restoreDir, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	child := exec.Command(os.Args[0], "-test.run=^TestMain_SecondInterruptTerminatesRestorePrompt$")
	ackReader, ackWriter, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer ackReader.Close()
	child.ExtraFiles = []*os.File{ackWriter}
	child.Env = append(os.Environ(),
		"STRATA_TEST_DOUBLE_INTERRUPT=1",
		"STRATA_TEST_DOUBLE_INTERRUPT_CONFIG="+configPath,
		"STRATA_TEST_DOUBLE_INTERRUPT_BACKUP="+backupPath,
		"STRATA_TEST_DOUBLE_INTERRUPT_DEST="+restoreDir,
		"STRATA_TEST_SIGNAL_RESET_ACK_FD=3",
	)
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	defer stdin.Close()
	stdoutPipe, err := child.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	stderrPipe, err := child.StderrPipe()
	if err != nil {
		t.Fatalf("StderrPipe: %v", err)
	}
	if err := child.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	_ = ackWriter.Close()
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- child.Wait()
	}()
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
		}
	})

	var stdout, stderr bytes.Buffer
	var stdoutMu, stderrMu sync.Mutex
	readStream := func(reader io.Reader, dst *bytes.Buffer, mu *sync.Mutex, promptCh chan<- struct{}) {
		scanner := bufio.NewReader(reader)
		for {
			b, err := scanner.ReadByte()
			if err != nil {
				return
			}
			mu.Lock()
			dst.WriteByte(b)
			if promptCh != nil && strings.Contains(dst.String(), "Restore destination is non-empty. Replace it? [y/N] ") {
				select {
				case promptCh <- struct{}{}:
				default:
				}
				promptCh = nil
			}
			mu.Unlock()
		}
	}

	promptSeen := make(chan struct{}, 1)
	go readStream(stdoutPipe, &stdout, &stdoutMu, nil)
	go readStream(stderrPipe, &stderr, &stderrMu, promptSeen)

	select {
	case <-promptSeen:
	case err := <-waitDone:
		t.Fatalf("child exited before prompt: %v", err)
	case <-time.After(5 * time.Second):
		stderrMu.Lock()
		currentStderr := stderr.String()
		stderrMu.Unlock()
		t.Fatalf("restore prompt not observed before timeout; stderr=%q", currentStderr)
	}

	if err := child.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("first interrupt: %v", err)
	}
	ackDone := make(chan error, 1)
	go func() {
		var marker [1]byte
		_, readErr := ackReader.Read(marker[:])
		ackDone <- readErr
	}()
	select {
	case ackErr := <-ackDone:
		if ackErr != nil {
			t.Fatalf("signal reset acknowledgement read: %v", ackErr)
		}
	case err := <-waitDone:
		t.Fatalf("child exited before signal-reset acknowledgement: %v", err)
	case <-time.After(5 * time.Second):
		stderrMu.Lock()
		currentStderr := stderr.String()
		stderrMu.Unlock()
		t.Fatalf("timed out waiting for signal-reset acknowledgement; stderr=%q", currentStderr)
	}
	if err := child.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("second interrupt: %v", err)
	}

	select {
	case err := <-waitDone:
		if err == nil {
			t.Fatal("child exited successfully, want interrupt termination")
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("child wait error = %v, want *exec.ExitError", err)
		}
	case <-time.After(5 * time.Second):
		_ = child.Process.Kill()
		stderrMu.Lock()
		currentStderr := stderr.String()
		stderrMu.Unlock()
		t.Fatalf("child remained stuck after second interrupt; stderr=%q", currentStderr)
	}
}

func TestMain_NoSpaceExit(t *testing.T) {
	if input := os.Getenv("STRATA_TEST_ENOSPC_INPUT"); input != "" {
		os.Args = []string{"strata", "--config", os.Getenv("STRATA_TEST_ENOSPC_CONFIG"), "add", input}
		main()
		return
	}
	if runtime.GOOS != "linux" {
		t.Skip("deterministic ENOSPC output requires Linux /dev/full")
	}
	directory := t.TempDir()
	config := filepath.Join(directory, "strata.yaml")
	input := filepath.Join(directory, "input.txt")
	if err := os.WriteFile(input, []byte("committed before output failure"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := cli.NewRootCommand()
	command.SetArgs([]string{"--config", config, "init"})
	var output bytes.Buffer
	command.SetOut(&output)
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := full.Close(); err != nil {
			t.Error(err)
		}
	})
	child := exec.Command(os.Args[0], "-test.run=^TestMain_NoSpaceExit$")
	child.Env = append(os.Environ(), "STRATA_TEST_ENOSPC_INPUT="+input, "STRATA_TEST_ENOSPC_CONFIG="+config)
	child.Stdout = full
	var stderr bytes.Buffer
	child.Stderr = &stderr
	err = child.Run()
	if child.ProcessState == nil || child.ProcessState.ExitCode() != cli.ExitIO || !strings.Contains(stderr.String(), "no space left on device") || !strings.HasPrefix(stderr.String(), "error:") {
		t.Fatalf("exit: %v; stderr: %q", err, stderr.String())
	}
	command = cli.NewRootCommand()
	command.SetArgs([]string{"--config", config, "scrub"})
	output.Reset()
	command.SetOut(&output)
	if err := command.Execute(); err != nil || output.String() != "issues=0\n" {
		t.Fatalf("reopen after output failure: %q, %v", output.String(), err)
	}
}

// A damaged data block must fail the process, with only the JSON error on stderr.
func TestMain_CorruptedStorageExit(t *testing.T) {
	if config := os.Getenv("STRATA_TEST_CORRUPT_CONFIG"); config != "" {
		os.Args = []string{"strata", "--json", "--config", config, "list"}
		main()
		return
	}
	directory := t.TempDir()
	config := filepath.Join(directory, "strata.yaml")
	input := filepath.Join(directory, "input.txt")
	if err := os.WriteFile(input, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	runRootCommand(t, "--config", config, "init")
	runRootCommand(t, "--config", config, "add", input)
	tables, err := filepath.Glob(filepath.Join(directory, ".strata", "data", "*.sst"))
	if err != nil || len(tables) == 0 {
		t.Fatalf("tables = %v, %v", tables, err)
	}
	data, err := os.ReadFile(tables[0])
	if err != nil {
		t.Fatal(err)
	}
	data[20] ^= 0xff
	if err := os.WriteFile(tables[0], data, 0o600); err != nil {
		t.Fatal(err)
	}

	child := exec.Command(os.Args[0], "-test.run=^TestMain_CorruptedStorageExit$")
	child.Env = append(os.Environ(), "STRATA_TEST_CORRUPT_CONFIG="+config)
	var stdout, stderr bytes.Buffer
	child.Stdout = &stdout
	child.Stderr = &stderr
	err = child.Run()
	if child.ProcessState == nil || child.ProcessState.ExitCode() != cli.ExitCorruption {
		t.Fatalf("exit: %v; stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 || !strings.HasPrefix(stderr.String(), `{"schema":"strata.v1"`) ||
		!strings.Contains(stderr.String(), `"code":"corruption"`) || strings.Count(stderr.String(), "\n") != 1 {
		t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func runRootCommand(t *testing.T, args ...string) {
	t.Helper()
	command := cli.NewRootCommand()
	command.SetArgs(args)
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetErr(&output)
	if err := command.Execute(); err != nil {
		t.Fatalf("strata %s: %v\noutput: %s", strings.Join(args, " "), err, output.String())
	}
}
