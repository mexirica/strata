package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/mexirica/strata/internal/progress"
	"github.com/spf13/cobra"
)

func TestProgressRenderer_RendersAndClosesLine(t *testing.T) {
	var stderr bytes.Buffer
	renderer := &progressRenderer{writer: &stderr}
	if err := renderer.Report(progress.Event{
		Operation: "get", Phase: "stream", BytesProcessed: 25, TotalBytes: 100,
	}); err != nil {
		t.Fatal(err)
	}
	if err := renderer.Report(progress.Event{
		Operation: "get", Phase: "stream", BytesProcessed: 50, TotalBytes: 100,
	}); err != nil {
		t.Fatal(err)
	}
	if err := renderer.Close(); err != nil {
		t.Fatal(err)
	}
	output := stderr.String()
	if !strings.HasPrefix(output, "\rget stream [=====               ]  25%") ||
		!strings.Contains(output, "\rget stream [==========          ]  50%") || !strings.HasSuffix(output, "\n") {
		t.Fatalf("progress output left incomplete line: %q", output)
	}
	if err := renderer.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Count(stderr.String(), "\n") != 1 {
		t.Fatalf("progress close added duplicate line ending: %q", stderr.String())
	}
}

func TestRunWithProgress_GatesInteractiveProgress(t *testing.T) {
	for _, tc := range []struct {
		name           string
		stdoutTerminal bool
		stderrTerminal bool
		json           bool
		quiet          bool
		noProgress     bool
		wantEnabled    bool
	}{
		{name: "interactive control", stdoutTerminal: true, stderrTerminal: true, wantEnabled: true},
		{name: "redirected stderr", stdoutTerminal: true},
		{name: "redirected stdout", stderrTerminal: true},
		{name: "JSON", stdoutTerminal: true, stderrTerminal: true, json: true},
		{name: "quiet", stdoutTerminal: true, stderrTerminal: true, quiet: true},
		{name: "no progress", stdoutTerminal: true, stderrTerminal: true, noProgress: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, err := os.CreateTemp(t.TempDir(), "stdout")
			if err != nil {
				t.Fatal(err)
			}
			defer stdout.Close()
			stderr, err := os.CreateTemp(t.TempDir(), "stderr")
			if err != nil {
				t.Fatal(err)
			}
			defer stderr.Close()

			terminalStates := map[uintptr]bool{
				stdout.Fd(): tc.stdoutTerminal,
				stderr.Fd(): tc.stderrTerminal,
			}
			checked := make(map[int]int)
			app := &application{
				jsonOutput: tc.json,
				quiet:      tc.quiet,
				noProgress: tc.noProgress,
				terminalCheck: func(fd int) bool {
					checked[fd]++
					return terminalStates[uintptr(fd)]
				},
			}
			cmd := &cobra.Command{}
			cmd.SetOut(stdout)
			cmd.SetErr(stderr)
			err = app.runWithProgress(cmd, func(reporter progress.Reporter) error {
				if gotEnabled := reporter != nil; gotEnabled != tc.wantEnabled {
					t.Fatalf("reporter enabled = %t, want %t", gotEnabled, tc.wantEnabled)
				}
				if reporter != nil {
					return reporter(progress.Event{Operation: "get", Phase: "stream"})
				}
				return context.Canceled
			})
			if tc.wantEnabled {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("disabled progress changed operation error: %v", err)
			}
			if checked[int(stdout.Fd())] != 1 || checked[int(stderr.Fd())] != 1 {
				t.Fatalf("terminal checks = %v; want both streams checked", checked)
			}
			if err := stderr.Sync(); err != nil {
				t.Fatal(err)
			}
			if _, err := stderr.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			output, err := os.ReadFile(stderr.Name())
			if err != nil {
				t.Fatal(err)
			}
			if gotOutput := len(output) != 0; gotOutput != tc.wantEnabled {
				t.Fatalf("progress output present = %t, want %t", gotOutput, tc.wantEnabled)
			}
		})
	}
}

func TestProgressRenderer_PropagatesWriteErrorsAndStillClosesLine(t *testing.T) {
	renderer := &progressRenderer{writer: progressErrorWriter{}}
	if err := renderer.Report(progress.Event{Operation: "gc", Phase: "mark"}); err == nil {
		t.Fatal("progress write error was ignored")
	}
	if err := renderer.Close(); err == nil {
		t.Fatal("progress close write error was ignored")
	}
}

type progressErrorWriter struct{}

func (progressErrorWriter) Write([]byte) (int, error) {
	return 0, errors.New("terminal write failed")
}
