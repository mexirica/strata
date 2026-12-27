package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/mexirica/strata/internal/progress"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const progressRefreshInterval = 100 * time.Millisecond

type progressRenderer struct {
	mu         sync.Mutex
	writer     io.Writer
	last       progress.Event
	lastWrite  time.Time
	lastWidth  int
	hasEvent   bool
	dirty      bool
	lineActive bool
	frames     uint64
}

func (a *application) runWithProgress(cmd *cobra.Command, operation func(progress.Reporter) error) (err error) {
	stderr, stderrIsFile := cmd.ErrOrStderr().(*os.File)
	stdout, stdoutIsFile := cmd.OutOrStdout().(*os.File)
	stderrIsTerminal := stderrIsFile && a.isTerminal(int(stderr.Fd()))
	stdoutIsTerminal := stdoutIsFile && a.isTerminal(int(stdout.Fd()))
	if !stderrIsTerminal || !stdoutIsTerminal || a.jsonOutput || a.quiet || a.noProgress {
		return operation(nil)
	}
	renderer := &progressRenderer{writer: stderr}
	defer func() { err = errors.Join(err, renderer.Close()) }()
	return operation(renderer.Report)
}

func (a *application) isTerminal(fd int) bool {
	if a.terminalCheck != nil {
		return a.terminalCheck(fd)
	}
	return term.IsTerminal(fd)
}

func (r *progressRenderer) Report(event progress.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = event
	r.hasEvent = true
	r.dirty = true
	now := time.Now()
	if !r.lastWrite.IsZero() && now.Sub(r.lastWrite) < progressRefreshInterval {
		return nil
	}
	return r.renderLocked(event)
}

func (r *progressRenderer) renderLocked(event progress.Event) error {
	line := formatProgress(event, r.frames)
	padding := r.lastWidth - len(line)
	if padding < 0 {
		padding = 0
	}
	text := "\r" + line + strings.Repeat(" ", padding)
	n, err := io.WriteString(r.writer, text)
	if err != nil {
		return fmt.Errorf("render progress: %w", err)
	}
	if n != len(text) {
		return fmt.Errorf("render progress: %w", io.ErrShortWrite)
	}
	r.lastWidth = len(line)
	r.lastWrite = time.Now()
	r.dirty = false
	r.frames++
	r.lineActive = true
	return nil
}

func (r *progressRenderer) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.hasEvent {
		return nil
	}
	var err error
	if r.dirty {
		err = r.renderLocked(r.last)
	}
	if r.lineActive {
		if _, writeErr := io.WriteString(r.writer, "\n"); writeErr != nil {
			err = errors.Join(err, fmt.Errorf("finish progress line: %w", writeErr))
		}
		r.lineActive = false
	}
	return err
}

func formatProgress(event progress.Event, frame uint64) string {
	var line strings.Builder
	fmt.Fprintf(&line, "%s %s ", event.Operation, event.Phase)
	if event.TotalBytes > 0 {
		percent := float64(event.BytesProcessed) / float64(event.TotalBytes)
		if percent > 1 {
			percent = 1
		}
		filled := int(percent * 20)
		fmt.Fprintf(&line, "[%s%s] %3.0f%%", strings.Repeat("=", filled), strings.Repeat(" ", 20-filled), percent*100)
	} else {
		spinners := [...]byte{'|', '/', '-', '\\'}
		line.WriteByte(spinners[frame%uint64(len(spinners))])
	}
	if event.BytesProcessed > 0 || event.TotalBytes > 0 {
		fmt.Fprintf(&line, " %s", humanize.Bytes(uint64(event.BytesProcessed)))
		if event.TotalBytes > 0 {
			fmt.Fprintf(&line, "/%s", humanize.Bytes(uint64(event.TotalBytes)))
		}
	}
	if event.ChunksProcessed > 0 {
		fmt.Fprintf(&line, " chunks=%d", event.ChunksProcessed)
	}
	if event.ManifestsProcessed > 0 {
		fmt.Fprintf(&line, " manifests=%d", event.ManifestsProcessed)
	}
	return line.String()
}
