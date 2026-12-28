package main

import (
	"fmt"
	"os"

	"github.com/mexirica/strata/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		// JSON mode is emitted by cli.Execute; plain mode owns its stderr here.
		if !cli.IsJSONError(err) {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		os.Exit(cli.ExitCode(err))
	}
}
