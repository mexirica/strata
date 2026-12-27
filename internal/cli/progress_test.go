package cli

import (
	"bytes"
	"context"
	"errors"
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

func TestRunWithProgress_DisablesForRedirectsJSONAndQuiet(t *testing.T) {
	for _, tc := range []struct {
		name             string
		json             bool
		quiet            bool
		noProgress       bool
		redirectedStdout bool
	}{
		{name: "redirected stderr"},
		{name: "redirected stdout", redirectedStdout: true},
		{name: "JSON", json: true},
		{name: "quiet", quiet: true},
		{name: "no progress", noProgress: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &application{jsonOutput: tc.json, quiet: tc.quiet, noProgress: tc.noProgress}
			cmd := &cobra.Command{}
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			if tc.redirectedStdout {
				cmd.SetOut(&bytes.Buffer{})
			}
			err := app.runWithProgress(cmd, func(reporter progress.Reporter) error {
				if reporter != nil {
					t.Fatal("progress reporter enabled when it should be disabled")
				}
				return context.Canceled
			})
			if !errors.Is(err, context.Canceled) || stderr.Len() != 0 {
				t.Fatalf("error=%v stderr=%q", err, stderr.String())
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
