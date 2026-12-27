package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/dustin/go-humanize"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/progress"
	"github.com/mexirica/strata/internal/repository"
	"github.com/spf13/cobra"
)

const listPageSize = 1000
const getOutputFlag = "output"

func (a *application) addCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "add <file>",
		Short: "Add a file to the repository",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			file, err := os.Open(args[0])
			if err != nil {
				return fmt.Errorf("open input file: %w", err)
			}
			defer file.Close()
			var manifestCID cid.CID
			if err := a.runWithProgress(cmd, func(reporter progress.Reporter) error {
				return a.withRepository(cmd.Context(), func(n *repository.Repository) error {
					var err error
					manifestCID, err = n.StoreWithProgress(cmd.Context(), filepath.Base(args[0]), file, reporter)
					if err != nil {
						return fmt.Errorf("add file: %w", err)
					}
					return nil
				})
			}); err != nil {
				return err
			}
			if a.jsonOutput {
				return a.writeSuccess(cmd, "add", map[string]any{"cid": manifestCID.String()})
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), manifestCID.String())
			return err
		},
	}
}

func (a *application) getCommand() *cobra.Command {
	var output string
	command := &cobra.Command{
		Use:   "get <cid> [directory]",
		Short: "Retrieve a file using its stored name",
		Long: "Restore a file into the current directory or an optional destination directory, " +
			"using the filename stored in its manifest. Use --output to choose an exact file path.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 || len(args) > 2 {
				return fmt.Errorf("%w: accepts a CID and optional destination directory, received %d arg(s)", ErrInvalidInput, len(args))
			}
			if cmd.Flags().Changed(getOutputFlag) {
				if len(args) == 2 {
					return fmt.Errorf("%w: --output cannot be combined with a destination directory", ErrInvalidInput)
				}
				if output == "" {
					return fmt.Errorf("%w: --output must not be empty", ErrInvalidInput)
				}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			manifestCID, err := cid.ParseCID(args[0])
			if err != nil {
				return fmt.Errorf("parse CID: %w", err)
			}
			directory := "."
			if len(args) == 2 {
				directory = args[1]
			}
			destination := output
			if err := a.runWithProgress(cmd, func(reporter progress.Reporter) error {
				return a.withRepository(cmd.Context(), func(n *repository.Repository) error {
					reader, manifest, err := n.RetrieveWithProgress(cmd.Context(), manifestCID, reporter)
					if err != nil {
						return fmt.Errorf("retrieve file: %w", err)
					}
					defer reader.Close()
					if destination == "" {
						destination, err = manifestDestination(directory, manifest.Name)
						if err != nil {
							return err
						}
					}
					return writeDestination(destination, reader)
				})
			}); err != nil {
				return err
			}
			if a.jsonOutput {
				return a.writeSuccess(cmd, "get", map[string]any{"cid": manifestCID.String(), "destination": filepath.Clean(destination)})
			}
			return nil
		},
	}
	command.Flags().StringVar(&output, getOutputFlag, "", "write to this exact file path instead of using the manifest filename")
	return command
}

func manifestDestination(directory, name string) (string, error) {
	if directory == "" {
		return "", fmt.Errorf("%w: destination directory is empty", ErrInvalidInput)
	}
	if name == "" {
		return "", fmt.Errorf("%w: manifest filename is empty", ErrInvalidInput)
	}
	if name == "." || name == ".." || !filepath.IsLocal(name) ||
		strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("%w: manifest filename %q is not a safe base filename", ErrInvalidInput, name)
	}
	return filepath.Join(directory, name), nil
}

// writeDestination stages the stream beside the destination and renames only
// after a successful copy and close, preserving an existing file on read errors.
func writeDestination(destination string, reader io.Reader) error {
	directory := filepath.Dir(destination)
	temporary, err := os.CreateTemp(directory, ".strata-get-*")
	if err != nil {
		return fmt.Errorf("create destination %q: %w", destination, err)
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if _, err := io.Copy(temporary, reader); err != nil {
		writeErr := fmt.Errorf("write destination %q: %w", destination, err)
		if closeErr := temporary.Close(); closeErr != nil {
			return errors.Join(writeErr, fmt.Errorf("close destination %q: %w", destination, closeErr))
		}
		return writeErr
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close destination %q: %w", destination, err)
	}
	if err := os.Rename(temporaryName, destination); err != nil {
		return fmt.Errorf("replace destination %q: %w", destination, err)
	}
	return nil
}

func (a *application) listCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List stored files",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.jsonOutput {
				return a.writeJSONList(cmd)
			}
			return a.withRepository(cmd.Context(), func(n *repository.Repository) error {
				writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				fmt.Fprintln(writer, "CID\tSIZE\tNAME")
				var cursor *cid.CID
				for {
					manifests, next, err := n.List(cmd.Context(), cursor, listPageSize)
					if err != nil {
						return fmt.Errorf("list files: %w", err)
					}
					for _, stored := range manifests {
						fmt.Fprintf(writer, "%s\t%s\t%s\n", stored.CID.String(), humanize.Bytes(uint64(stored.Manifest.Size)), stored.Manifest.Name)
					}
					if next == nil {
						break
					}
					cursor = next
				}
				return writer.Flush()
			})
		},
	}
}

// writeJSONList stages the complete envelope on disk, keeping only one page in
// memory and withholding stdout until listing and repository close succeed.
func (a *application) writeJSONList(cmd *cobra.Command) (err error) {
	staged, err := os.CreateTemp("", "strata-list-*.json")
	if err != nil {
		return fmt.Errorf("create listing temporary file: %w", err)
	}
	defer func() {
		if closeErr := staged.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close listing temporary file: %w", closeErr))
		}
		if removeErr := os.Remove(staged.Name()); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("remove listing temporary file: %w", removeErr))
		}
	}()
	writer := bufio.NewWriter(staged)
	if _, err := fmt.Fprintf(writer, `{"schema":%q,"ok":true,"command":"list","data":{"items":[`, SchemaVersion); err != nil {
		return fmt.Errorf("write listing header: %w", err)
	}
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	if err := a.withRepository(cmd.Context(), func(n *repository.Repository) error {
		var cursor *cid.CID
		first := true
		for {
			manifests, next, err := n.List(cmd.Context(), cursor, listPageSize)
			if err != nil {
				return fmt.Errorf("list files: %w", err)
			}
			for _, stored := range manifests {
				if !first {
					if _, err := writer.WriteString(","); err != nil {
						return fmt.Errorf("write listing separator: %w", err)
					}
				}
				item := struct {
					CID  string `json:"cid"`
					Size int64  `json:"size"`
					Name string `json:"name"`
				}{stored.CID.String(), stored.Manifest.Size, stored.Manifest.Name}
				if err := encoder.Encode(item); err != nil {
					return fmt.Errorf("encode listing item: %w", err)
				}
				first = false
			}
			if next == nil {
				break
			}
			cursor = next
		}
		if _, err := writer.WriteString("]}}\n"); err != nil {
			return fmt.Errorf("write listing footer: %w", err)
		}
		if err := writer.Flush(); err != nil {
			return fmt.Errorf("flush listing temporary file: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := staged.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind listing temporary file: %w", err)
	}
	if _, err := io.Copy(cmd.OutOrStdout(), staged); err != nil {
		return fmt.Errorf("write JSON listing: %w", err)
	}
	return nil
}

func (a *application) removeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <cid>",
		Short: "Remove a file manifest",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			manifestCID, err := cid.ParseCID(args[0])
			if err != nil {
				return fmt.Errorf("parse CID: %w", err)
			}
			if err := a.withRepository(cmd.Context(), func(n *repository.Repository) error {
				if err := n.Delete(cmd.Context(), manifestCID); err != nil {
					return fmt.Errorf("remove file: %w", err)
				}
				return nil
			}); err != nil {
				return err
			}
			if a.jsonOutput {
				return a.writeSuccess(cmd, "remove", map[string]any{"cid": manifestCID.String()})
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), manifestCID.String())
			return err
		},
	}
}
