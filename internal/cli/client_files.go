package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/jtsang4/lanesh/internal/files"
	"github.com/jtsang4/lanesh/internal/protocol"
)

func newReadCmd() *cobra.Command {
	var linesSpec, outPath string
	var offset, limit int64
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "read <machine>:<path>",
		Short:   "Read a file from a machine",
		Example: "  lanesh read devbox:~/repo/main.go --lines 1-80\n  lanesh read devbox:/tmp/screen.png -o ./screen.png",
		Args:    cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			machine, remotePath, err := parseTarget(args, false)
			if err != nil {
				return err
			}
			startLine, endLine, err := parseLineRange(linesSpec)
			if err != nil {
				return err
			}
			singleChunk := startLine > 0 || endLine > 0 || offset > 0 || limit > 0 || asJSON
			if singleChunk {
				var res protocol.FileReadResult
				err := c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(machine)+"/files/read",
					protocol.FileReadParams{
						Path: remotePath, StartLine: startLine, EndLine: endLine, Offset: offset, Limit: limit,
					}, &res)
				if err != nil {
					return err
				}
				if asJSON {
					return printJSON(cmd.OutOrStdout(), res)
				}
				data, err := decodeFileContent(res)
				if err != nil {
					return err
				}
				return writeCLIOutput(cmd.OutOrStdout(), outPath, data)
			}

			data, err := downloadRemoteFile(cmd.Context(), c, machine, remotePath)
			if err != nil {
				return err
			}
			return writeCLIOutput(cmd.OutOrStdout(), outPath, data)
		},
	}
	addClientFlags(cmd)
	cmd.Flags().StringVar(&linesSpec, "lines", "", "1-based line range, e.g. 1-50 or 20-")
	cmd.Flags().Int64Var(&offset, "offset", 0, "byte offset")
	cmd.Flags().Int64Var(&limit, "limit", 0, "max bytes to read")
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "write output to a local file instead of stdout")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

// downloadRemoteFile reads a whole remote file in base64 chunks so raw bytes
// are preserved verbatim and recognized images above files.MaxImageInline are
// not short-circuited by the inline-image branch.
func downloadRemoteFile(ctx context.Context, c laneClient, machine, remotePath string) ([]byte, error) {
	var buf bytes.Buffer
	var curOff int64
	for {
		var res protocol.FileReadResult
		err := c.do(ctx, http.MethodPost, "/machines/"+url.PathEscape(machine)+"/files/read",
			protocol.FileReadParams{
				Path:     remotePath,
				Offset:   curOff,
				Limit:    256 << 10,
				Encoding: protocol.EncodingBase64,
			}, &res)
		if err != nil {
			return nil, err
		}
		chunk, err := decodeFileContent(res)
		if err != nil {
			return nil, err
		}
		if res.Truncated && len(chunk) == 0 {
			return nil, fmt.Errorf("download of %s:%s stopped early: server returned truncated empty chunk at offset %d", machine, remotePath, curOff)
		}
		buf.Write(chunk)
		if !res.Truncated {
			break
		}
		curOff += int64(len(chunk))
		if curOff >= res.Size {
			break
		}
	}
	return buf.Bytes(), nil
}

func encodeFileContent(raw []byte) (content, encoding string) {
	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
		return base64.StdEncoding.EncodeToString(raw), protocol.EncodingBase64
	}
	return string(raw), protocol.EncodingUTF8
}

func decodeFileContent(res protocol.FileReadResult) ([]byte, error) {
	if res.Encoding == protocol.EncodingBase64 {
		return base64.StdEncoding.DecodeString(res.Content)
	}
	return []byte(res.Content), nil
}

func writeCLIOutput(stdout io.Writer, outPath string, data []byte) error {
	if outPath == "" {
		_, err := stdout.Write(data)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o750); err != nil {
		return err
	}
	return os.WriteFile(outPath, data, 0o600)
}

func newWriteCmd() *cobra.Command {
	var srcFile, modeStr string
	var overwrite, createDirs, asJSON bool
	cmd := &cobra.Command{
		Use:     "write <machine>:<path>",
		Short:   "Write a file (up to 1 MiB) to a machine from a local file or stdin",
		Example: "  echo 'hello' | lanesh write devbox:/tmp/hi.txt --overwrite\n  lanesh write devbox:~/notes/todo.md -f ./todo.md --create-dirs",
		Args:    cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			machine, remotePath, err := parseTarget(args, false)
			if err != nil {
				return err
			}
			var raw []byte
			if srcFile != "" {
				raw, err = os.ReadFile(srcFile) //nolint:gosec // User-supplied source file.
				if err != nil {
					return err
				}
			} else {
				raw, err = io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return err
				}
			}
			var mode uint32
			if modeStr != "" {
				parsed, err := strconv.ParseUint(modeStr, 8, 32)
				if err != nil {
					return fmt.Errorf("invalid --mode %q (expected octal, e.g. 0755): %w", modeStr, err)
				}
				mode = uint32(parsed)
			}
			content, enc := encodeFileContent(raw)
			var res protocol.FileWriteResult
			err = c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(machine)+"/files/write",
				protocol.FileWriteParams{
					Path: remotePath, Content: content, Encoding: enc,
					Overwrite: overwrite, CreateDirs: createDirs, Mode: mode,
				}, &res)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "wrote %s to %s:%s\n", fmtBytes(res.Size), machine, res.Path)
			return nil
		},
	}
	addClientFlags(cmd)
	cmd.Flags().StringVarP(&srcFile, "file", "f", "", "read content from this local file (default: stdin)")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "replace existing file")
	cmd.Flags().BoolVar(&createDirs, "create-dirs", false, "create parent directories")
	cmd.Flags().StringVar(&modeStr, "mode", "", "Unix permissions in octal, e.g. 0755")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newEditCmd() *cobra.Command {
	var oldText, newText, editsFile string
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "edit <machine>:<path>",
		Short:   "Apply unique text replacements to a remote UTF-8 file",
		Example: "  lanesh edit devbox:~/app/config.yaml --old 'debug: false' --new 'debug: true'",
		Args:    cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			machine, remotePath, err := parseTarget(args, false)
			if err != nil {
				return err
			}
			var ops []protocol.FileEditOp
			if editsFile != "" {
				raw, err := os.ReadFile(editsFile) //nolint:gosec // User-supplied edits file.
				if err != nil {
					return err
				}
				if err := json.Unmarshal(raw, &ops); err != nil {
					return fmt.Errorf("parse %s: %w", editsFile, err)
				}
			} else {
				if oldText == "" {
					return errors.New("provide --old/--new or --edits-file")
				}
				ops = []protocol.FileEditOp{{OldText: oldText, NewText: newText}}
			}
			var res protocol.FileEditResult
			if err := c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(machine)+"/files/edit",
				protocol.FileEditParams{Path: remotePath, Edits: ops}, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			if res.Diff == "" {
				fmt.Fprintf(cmd.OutOrStdout(), "%s:%s unchanged\n", machine, res.Path)
				return nil
			}
			fmt.Fprint(cmd.OutOrStdout(), res.Diff)
			return nil
		},
	}
	addClientFlags(cmd)
	cmd.Flags().StringVar(&oldText, "old", "", "exact text to replace (must occur once)")
	cmd.Flags().StringVar(&newText, "new", "", "replacement text")
	cmd.Flags().StringVar(&editsFile, "edits-file", "", "JSON file with [{old_text, new_text}, ...] edits")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newLsCmd() *cobra.Command {
	var depth int
	var all, asJSON bool
	cmd := &cobra.Command{
		Use:     "ls <machine>[:<path>]",
		Short:   "List a directory on a machine",
		Example: "  lanesh ls devbox:~/workspace --depth 2",
		Args:    cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			machine, remotePath, err := parseTarget(args, true)
			if err != nil {
				return err
			}
			var res protocol.FileListResult
			if err := c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(machine)+"/files/list",
				protocol.FileListParams{Path: remotePath, MaxDepth: depth, IncludeHidden: all}, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			for _, e := range res.Entries {
				if e.Dir {
					fmt.Fprintf(cmd.OutOrStdout(), "%s/\n", e.Path)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "%s\t(%s)\n", e.Path, fmtBytes(e.Size))
				}
			}
			if res.Truncated {
				fmt.Fprintf(cmd.ErrOrStderr(), "(truncated at %d entries)\n", len(res.Entries))
			}
			return nil
		},
	}
	addClientFlags(cmd)
	cmd.Flags().IntVar(&depth, "depth", 4, "max directory depth")
	cmd.Flags().BoolVarP(&all, "all", "a", false, "include hidden dotfiles and dotdirs")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newGrepCmd() *cobra.Command {
	var glob string
	var regex, caseSensitive, asJSON bool
	var maxMatches int
	cmd := &cobra.Command{
		Use:     "grep <machine>[:<path>] <pattern>",
		Short:   "Search text files on a machine",
		Example: "  lanesh grep devbox:~/repo 'TODO' --glob '*.go'",
		Args:    cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			var machine, remotePath, pattern string
			if len(args) == 2 {
				var err error
				machine, remotePath, err = parseTarget(args[:1], true)
				if err != nil {
					return err
				}
				pattern = args[1]
			} else {
				machine, remotePath, pattern = args[0], args[1], args[2]
			}
			var res protocol.FileGrepResult
			if err := c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(machine)+"/files/grep",
				protocol.FileGrepParams{
					Path: remotePath, Pattern: pattern, Regex: regex,
					IgnoreCase: !caseSensitive, Glob: glob, MaxMatches: maxMatches,
				}, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			for _, m := range res.Matches {
				fmt.Fprintf(cmd.OutOrStdout(), "%s:%d: %s\n", m.Path, m.Line, m.Text)
			}
			if res.Truncated {
				fmt.Fprintf(cmd.ErrOrStderr(), "(stopped at %d matches)\n", len(res.Matches))
			}
			return nil
		},
	}
	addClientFlags(cmd)
	cmd.Flags().BoolVar(&regex, "regex", false, "treat pattern as a Go regular expression")
	cmd.Flags().BoolVarP(&caseSensitive, "case-sensitive", "s", false, "case-sensitive match")
	cmd.Flags().StringVar(&glob, "glob", "", "filename glob filter, e.g. *.go")
	cmd.Flags().IntVar(&maxMatches, "max", 100, "maximum matches (up to 500)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newCpCmd() *cobra.Command {
	var overwrite, asJSON bool
	cmd := &cobra.Command{
		Use:   "cp <src> <dst>",
		Short: "Copy a file or directory between machines (or local and remote)",
		Example: "  lanesh cp alpha:~/dist/app.pkg beta:~/Downloads/app.pkg\n" +
			"  lanesh cp ./build.zip bytemac:~/Downloads/build.zip --overwrite",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			srcM, srcP, srcRemote := splitRemote(args[0])
			dstM, dstP, dstRemote := splitRemote(args[1])
			if !srcRemote && !dstRemote {
				return errors.New("at least one of src or dst must be remote (<machine>:<path>)")
			}
			if (srcRemote && srcP == "") || (dstRemote && dstP == "") {
				return errors.New("remote path cannot be empty")
			}

			// If either side is local, prefer streaming transfer when this machine is joined to the lane.
			if !srcRemote || !dstRemote {
				self := c.detectLocalMachine(cmd.Context(), nil)
				if self != "" {
					if !srcRemote {
						abs, err := filepath.Abs(srcP)
						if err != nil {
							return err
						}
						srcM, srcP, srcRemote = self, abs, true
					}
					if !dstRemote {
						abs, err := filepath.Abs(dstP)
						if err != nil {
							return err
						}
						dstM, dstP, dstRemote = self, abs, true
					}
				}
			}

			if srcRemote && dstRemote {
				var res protocol.TransferResult
				err := c.doLong(cmd.Context(), http.MethodPost, "/transfer", map[string]any{
					"from_machine": srcM, "from_path": srcP,
					"to_machine": dstM, "to_path": dstP,
					"overwrite": overwrite,
				}, &res)
				if err != nil {
					return err
				}
				if asJSON {
					return printJSON(cmd.OutOrStdout(), res)
				}
				sha := ""
				if res.SHA256 != "" {
					sha = " (sha256 " + res.SHA256 + ")"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "copied %d file(s) (%s) %s:%s -> %s:%s%s\n",
					res.Files, fmtBytes(res.Bytes), srcM, srcP, dstM, dstP, sha)
				return nil
			}

			// Fallback when this machine is not joined to the lane: inline read/write for single files <= 1 MiB.
			if !srcRemote {
				info, err := os.Stat(srcP)
				if err != nil {
					return err
				}
				if info.IsDir() || info.Size() > files.MaxInline {
					return fmt.Errorf("copying directories or files over %s from an unjoined machine requires joining this machine with `lanesh join`", fmtBytes(files.MaxInline))
				}
				raw, err := os.ReadFile(srcP) //nolint:gosec // User-supplied source file.
				if err != nil {
					return err
				}
				content, enc := encodeFileContent(raw)
				var res protocol.FileWriteResult
				err = c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(dstM)+"/files/write",
					protocol.FileWriteParams{
						Path: dstP, Content: content, Encoding: enc, Overwrite: overwrite, CreateDirs: true,
					}, &res)
				if err != nil {
					return err
				}
				if asJSON {
					return printJSON(cmd.OutOrStdout(), res)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "copied 1 file (%s) %s -> %s:%s\n", fmtBytes(res.Size), srcP, dstM, res.Path)
				return nil
			}

			// Remote -> local fallback.
			if !overwrite {
				if _, err := os.Stat(dstP); err == nil {
					return fmt.Errorf("%s already exists (pass --overwrite to replace)", dstP)
				}
			}
			data, err := downloadRemoteFile(cmd.Context(), c, srcM, srcP)
			if err != nil {
				return fmt.Errorf("%w (for directories or files over %s, join this machine with `lanesh join`)", err, fmtBytes(files.MaxInline))
			}
			if err := writeCLIOutput(cmd.OutOrStdout(), dstP, data); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), map[string]any{"path": dstP, "bytes": len(data), "files": 1})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "copied 1 file (%s) %s:%s -> %s\n", fmtBytes(int64(len(data))), srcM, srcP, dstP)
			return nil
		},
	}
	addClientFlags(cmd)
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "replace existing destination")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}
