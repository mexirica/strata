package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		{name: "corruption", err: errors.New("corruption"), want: ExitUnknown},
		{name: "cancellation", err: context.Canceled, want: ExitCancellation},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExitCode(tc.err); got != tc.want {
				t.Fatalf("ExitCode() = %d, want %d", got, tc.want)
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
