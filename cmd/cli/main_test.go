package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
