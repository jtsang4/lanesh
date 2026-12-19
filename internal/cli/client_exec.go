package cli

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/jtsang4/lanesh/internal/protocol"
)

const cliExecChunkWait = 30 * time.Second

func newExecCmd() *cobra.Command {
	var cwd, skill, shell string
	var envPairs []string
	var timeout time.Duration
	var bg, readStdin, asJSON bool
	cmd := &cobra.Command{
		Use:   "exec <machine> [flags] -- <command...>",
		Short: "Run a shell command on a machine and stream its output",
		Example: "  lanesh exec devbox -- uname -a\n" +
			"  lanesh exec devbox --cwd ~/repo -- go test ./...\n" +
			"  lanesh exec devbox --bg -- ./scripts/serve.sh",
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			machine := args[0]
			command := strings.Join(args[1:], " ")

			var envMap map[string]string
			if len(envPairs) > 0 {
				envMap = make(map[string]string, len(envPairs))
				for _, kv := range envPairs {
					k, v, ok := strings.Cut(kv, "=")
					if !ok || k == "" {
						return fmt.Errorf("invalid --env %q: expected KEY=VALUE", kv)
					}
					envMap[k] = v
				}
			}

			var stdinData string
			if readStdin {
				raw, err := io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return err
				}
				stdinData = string(raw)
			}

			// Cap each HTTP round trip at 30s so multi-minute commands stay well
			// below reverse proxy timeouts (such as Cloudflare's 100s origin timeout).
			firstWait := cliExecChunkWait
			var deadline time.Time
			if timeout > 0 {
				deadline = time.Now().Add(timeout)
				if timeout < firstWait {
					firstWait = timeout
				}
			}
			req := protocol.ExecParams{
				Command:    command,
				Cwd:        cwd,
				Skill:      skill,
				Shell:      shell,
				Env:        envMap,
				Stdin:      stdinData,
				Background: bg,
				TimeoutMS:  int(firstWait.Milliseconds()),
			}
			var st protocol.JobStatus
			if err := c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(machine)+"/exec", req, &st); err != nil {
				return err
			}
			if bg {
				if asJSON {
					return printJSON(cmd.OutOrStdout(), st)
				}
				fmt.Fprintln(cmd.OutOrStdout(), st.JobID)
				return nil
			}

			var outBuf, errBuf bytes.Buffer
			writeOut := func(s string) {
				if s == "" {
					return
				}
				if asJSON {
					outBuf.WriteString(s)
				} else {
					fmt.Fprint(cmd.OutOrStdout(), s)
				}
			}
			writeErr := func(s string) {
				if s == "" {
					return
				}
				if asJSON {
					errBuf.WriteString(s)
				} else {
					fmt.Fprint(cmd.ErrOrStderr(), s)
				}
			}

			var outOff, errOff int64
			needRead := st.Status == protocol.JobRunning || st.OutputTruncated
			if !st.OutputTruncated {
				writeOut(st.Stdout)
				writeErr(st.Stderr)
				outOff, errOff = st.StdoutBytes, st.StderrBytes
			}

			status := st.Status
			exitCode := st.ExitCode
			for needRead {
				wait := cliExecChunkWait
				if !deadline.IsZero() {
					rem := time.Until(deadline)
					if rem <= 0 && status == protocol.JobRunning {
						fmt.Fprintf(cmd.ErrOrStderr(), "timed out after %s; job %s is still running on %s\n", timeout, st.JobID, machine)
						fmt.Fprintf(cmd.ErrOrStderr(), "follow with: lanesh jobs read %s %s --follow\n", machine, st.JobID)
						return exitError{code: 124}
					}
					if rem > 0 && rem < wait {
						wait = rem
					}
				}
				var rr protocol.JobReadResult
				err := c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(machine)+"/jobs/"+url.PathEscape(st.JobID)+"/read",
					protocol.JobReadParams{
						Stream:       "both",
						Offset:       outOff,
						StderrOffset: errOff,
						Limit:        64 << 10,
						WaitMS:       int(wait.Milliseconds()),
					}, &rr)
				if err != nil {
					return err
				}
				writeOut(rr.Data)
				writeErr(rr.StderrData)
				outOff, errOff = rr.NextOffset, rr.StderrNextOffset
				status = rr.Status
				exitCode = rr.ExitCode
				if rr.EOF && outOff >= rr.Total && errOff >= rr.StderrTotal {
					break
				}
			}

			if asJSON {
				st.Status = status
				st.ExitCode = exitCode
				st.Stdout = outBuf.String()
				st.Stderr = errBuf.String()
				st.StdoutBytes = outOff
				st.StderrBytes = errOff
				st.OutputTruncated = false
				if err := printJSON(cmd.OutOrStdout(), st); err != nil {
					return err
				}
			}
			if status == protocol.JobExited && exitCode != nil && *exitCode != 0 {
				return exitError{code: *exitCode}
			}
			if status == protocol.JobKilled || status == protocol.JobLost {
				return exitError{code: 1}
			}
			return nil
		},
	}
	addClientFlags(cmd)
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory on the machine")
	cmd.Flags().StringVar(&skill, "skill", "", "run in this skill's directory")
	cmd.Flags().StringVar(&shell, "shell", "", "shell to use instead of the machine default")
	cmd.Flags().StringArrayVarP(&envPairs, "env", "e", nil, "environment variable KEY=VALUE (repeatable)")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "overall wait timeout before detaching (0 = wait until exit)")
	cmd.Flags().BoolVar(&bg, "bg", false, "start in background and print the job ID")
	cmd.Flags().BoolVar(&readStdin, "stdin", false, "pass local stdin to the remote command")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newJobsCmd() *cobra.Command {
	var all, finished, asJSON bool
	cmd := &cobra.Command{
		Use:   "jobs <machine>",
		Short: "List or manage background jobs on a machine",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			path := "/machines/" + url.PathEscape(args[0]) + "/jobs"
			if all {
				path += "?all=true"
			}
			var res protocol.JobListResult
			if err := c.do(cmd.Context(), http.MethodGet, path, nil, &res); err != nil {
				return err
			}
			var jobs []protocol.JobStatus
			for _, j := range res.Jobs {
				if !finished && j.Status != protocol.JobRunning {
					continue
				}
				jobs = append(jobs, j)
			}
			if asJSON {
				if jobs == nil {
					jobs = []protocol.JobStatus{}
				}
				return printJSON(cmd.OutOrStdout(), jobs)
			}
			rows := make([][]string, 0, len(jobs))
			for _, j := range jobs {
				state := j.Status
				if j.Status == protocol.JobExited && j.ExitCode != nil {
					state = fmt.Sprintf("exited(%d)", *j.ExitCode)
				}
				cmdLine := ellipsis(strings.Join(strings.Fields(j.Command), " "), 79)
				dur := (time.Duration(j.DurationMS) * time.Millisecond).Round(100 * time.Millisecond)
				rows = append(rows, []string{j.JobID, state, dur.String(), cmdLine})
			}
			table(cmd.OutOrStdout(), "JOB\tSTATE\tDURATION\tCOMMAND", rows)
			return nil
		},
	}
	addClientFlags(cmd)
	cmd.Flags().BoolVar(&all, "all", false, "include jobs started with other access keys")
	cmd.Flags().BoolVar(&finished, "finished", false, "include recently finished jobs")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")

	var stream, waitUntil, match string
	var offset, stderrOffset int64
	var limit int
	var waitDur, idleDur time.Duration
	var follow, readJSON bool
	readCmd := &cobra.Command{
		Use:   "read <machine> <job-id>",
		Short: "Read or follow output from a job",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			machine, jobID := args[0], args[1]
			if follow && stream == "" {
				stream = "both"
			}
			for {
				w := waitDur
				if follow && w == 0 {
					w = cliExecChunkWait
				}
				var res protocol.JobReadResult
				err := c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(machine)+"/jobs/"+url.PathEscape(jobID)+"/read",
					protocol.JobReadParams{
						Stream:       stream,
						Offset:       offset,
						StderrOffset: stderrOffset,
						Limit:        limit,
						WaitMS:       int(w.Milliseconds()),
						WaitUntil:    waitUntil,
						IdleMS:       int(idleDur.Milliseconds()),
						Match:        match,
					}, &res)
				if err != nil {
					return err
				}
				if readJSON {
					return printJSON(cmd.OutOrStdout(), res)
				}
				if res.Stream == "both" {
					fmt.Fprint(cmd.OutOrStdout(), res.Data)
					fmt.Fprint(cmd.ErrOrStderr(), res.StderrData)
					offset, stderrOffset = res.NextOffset, res.StderrNextOffset
					if !follow || (res.EOF && offset >= res.Total && stderrOffset >= res.StderrTotal) {
						return nil
					}
					continue
				}
				if res.Stream == "stderr" {
					fmt.Fprint(cmd.ErrOrStderr(), res.Data)
				} else {
					fmt.Fprint(cmd.OutOrStdout(), res.Data)
				}
				offset = res.NextOffset
				if !follow || (res.EOF && offset >= res.Total) {
					return nil
				}
			}
		},
	}
	readCmd.Flags().StringVar(&stream, "stream", "both", "stdout, stderr, or both")
	readCmd.Flags().Int64Var(&offset, "offset", 0, "byte offset (stdout when stream=both)")
	readCmd.Flags().Int64Var(&stderrOffset, "stderr-offset", 0, "stderr byte offset when stream=both")
	readCmd.Flags().IntVar(&limit, "limit", 64<<10, "max bytes per read")
	readCmd.Flags().DurationVar(&waitDur, "wait", 0, "wait up to this duration (max 60s)")
	readCmd.Flags().StringVar(&waitUntil, "until", "", "wait condition: output, idle, or exit")
	readCmd.Flags().DurationVar(&idleDur, "idle", 0, "quiet window for --until=idle")
	readCmd.Flags().StringVar(&match, "match", "", "Go regex; wake when new output matches")
	readCmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep reading until the job exits")
	readCmd.Flags().BoolVar(&readJSON, "json", false, "output JSON")

	var closeStdin bool
	writeCmd := &cobra.Command{
		Use:   "write <machine> <job-id> [data]",
		Short: "Write to a background job's stdin",
		Args:  cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			var data string
			if len(args) == 3 {
				data = args[2]
			} else if !closeStdin {
				raw, err := io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return err
				}
				data = string(raw)
			}
			return c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(args[0])+"/jobs/"+url.PathEscape(args[1])+"/write",
				protocol.JobWriteParams{Data: data, CloseStdin: closeStdin}, nil)
		},
	}
	writeCmd.Flags().BoolVar(&closeStdin, "close", false, "close stdin after writing")

	var signal string
	killCmd := &cobra.Command{
		Use:   "kill <machine> <job-id>",
		Short: "Stop a running job and its children",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			var st protocol.JobStatus
			if err := c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(args[0])+"/jobs/"+url.PathEscape(args[1])+"/kill",
				protocol.JobKillParams{Signal: signal}, &st); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "job %s: %s\n", st.JobID, st.Status)
			return nil
		},
	}
	killCmd.Flags().StringVar(&signal, "signal", "KILL", "TERM, INT, or KILL")

	cmd.AddCommand(readCmd, writeCmd, killCmd)
	return cmd
}
