package cli

import (
	"bufio"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/jtsang4/lanesh/internal/protocol"
)

func newConnectCmd() *cobra.Command {
	var key, machine string
	cmd := &cobra.Command{
		Use:   "connect <lane-url>",
		Short: "Save a lane URL and access key for client commands",
		Example: "  lanesh connect https://lanesh.example.com/lanes/ln_xxx --key lsk_xxx\n" +
			"  lanesh connect https://lanesh.example.com/lanes/ln_xxx/mcp --key lsk_xxx",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if key == "" {
				fmt.Fprint(cmd.ErrOrStderr(), "Access key: ")
				if term.IsTerminal(int(os.Stdin.Fd())) { //nolint:gosec // File descriptors fit in int.
					b, err := term.ReadPassword(int(os.Stdin.Fd())) //nolint:gosec // See above.
					fmt.Fprintln(cmd.ErrOrStderr())
					if err != nil {
						return err
					}
					key = string(b)
				} else {
					line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
					key = line
				}
			}
			c, err := newLaneClient(args[0], key, machine)
			if err != nil {
				return err
			}
			var ms []clientMachine
			if err := c.do(cmd.Context(), http.MethodGet, "/machines", nil, &ms); err != nil {
				return fmt.Errorf("connect failed: %w", err)
			}
			if c.machine == "" {
				c.machine = c.detectLocalMachine(cmd.Context(), ms)
			}
			p, err := paths()
			if err != nil {
				return err
			}
			raw, err := toml.Marshal(clientConfig{LaneURL: c.laneURL(), AccessKey: c.accessKey, Machine: c.machine}) //nolint:gosec // Written with 0600 permissions to client.toml.
			if err != nil {
				return err
			}
			if err := os.MkdirAll(p.Home, 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(p.ClientConfig(), raw, 0o600); err != nil {
				return err
			}
			online := 0
			for _, m := range ms {
				if m.Online {
					online++
				}
			}
			selfNote := ""
			if c.machine != "" {
				selfNote = fmt.Sprintf(" as %q", c.machine)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Connected to %s%s (%d/%d machines online).\n", c.laneURL(), selfNote, online, len(ms))
			return nil
		},
	}
	cmd.Flags().StringVar(&key, "key", "", "lane access key (prompted when omitted)")
	cmd.Flags().StringVar(&machine, "machine", "", "this machine's name in the lane (auto-detected if joined)")
	return cmd
}

func newDisconnectCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "disconnect",
		Short: "Forget the saved lane access key",
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := paths()
			if err != nil {
				return err
			}
			if err := os.Remove(p.ClientConfig()); err != nil && !os.IsNotExist(err) {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Disconnected.")
			return nil
		},
	}
}

func newMachinesCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "machines",
		Short: "List machines in the connected lane",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			var ms []clientMachine
			if err := c.do(cmd.Context(), http.MethodGet, "/machines", nil, &ms); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), ms)
			}
			self := c.detectLocalMachine(cmd.Context(), ms)
			rows := make([][]string, 0, len(ms))
			for _, m := range ms {
				name := m.Name
				if self != "" && strings.EqualFold(self, m.Name) {
					name += " (you)"
				}
				state := "online"
				if !m.Online {
					state = "offline since " + m.LastSeen.Local().Format(time.DateTime)
				}
				shell := m.Environment.DefaultShell
				if shell == "" {
					shell = "-"
				}
				rows = append(rows, []string{
					name, m.OS + "/" + m.Arch, shell, fmt.Sprint(m.SkillCount),
					map[bool]string{true: "yes", false: "no"}[m.Policy.AllowExec], state,
				})
			}
			table(cmd.OutOrStdout(), "NAME\tPLATFORM\tSHELL\tSKILLS\tEXEC\tSTATE", rows)
			return nil
		},
	}
	addClientFlags(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newDescribeCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "describe <machine>",
		Short: "Show a machine's environment, permissions and skills",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			var res protocol.DescribeResult
			if err := c.do(cmd.Context(), http.MethodGet, "/machines/"+url.PathEscape(args[0])+"/describe", nil, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			w := cmd.OutOrStdout()
			env := res.Environment
			fmt.Fprintf(w, "Machine: %s (%s/%s), user %s, home %s\n", args[0], env.OS, env.Arch, env.User, env.Home)
			fmt.Fprintf(w, "Shell:   %s", env.DefaultShell)
			if len(env.Shells) > 1 {
				fmt.Fprintf(w, " (all: %s)", strings.Join(env.Shells, ", "))
			}
			fmt.Fprintln(w)
			fmt.Fprintf(w, "Policy:  expose_skills=%v, allow_exec=%v\n", res.Policy.ExposeSkills, res.Policy.AllowExec)
			if len(res.Skills.Skills) == 0 {
				fmt.Fprintln(w, "Skills:  none")
				return nil
			}
			fmt.Fprintf(w, "Skills (%d):\n", len(res.Skills.Skills))
			for _, sk := range res.Skills.Skills {
				fmt.Fprintf(w, "  - %s: %s\n", sk.Name, sk.Description)
			}
			return nil
		},
	}
	addClientFlags(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newSkillsCmd() *cobra.Command {
	var machine string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "skills [query]",
		Short: "Search, read or grep skills across machines",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if len(args) == 1 {
				q.Set("q", args[0])
			}
			if machine != "" {
				q.Set("machine", machine)
			}
			path := "/skills"
			if enc := q.Encode(); enc != "" {
				path += "?" + enc
			}
			var items []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Machine     string `json:"machine"`
				Online      bool   `json:"online"`
				Source      string `json:"source"`
			}
			if err := c.do(cmd.Context(), http.MethodGet, path, nil, &items); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), items)
			}
			rows := make([][]string, 0, len(items))
			for _, it := range items {
				m := it.Machine
				if !it.Online {
					m += " (offline)"
				}
				desc := ellipsis(it.Description, 79)
				rows = append(rows, []string{it.Name, m, desc})
			}
			table(cmd.OutOrStdout(), "SKILL\tMACHINE\tDESCRIPTION", rows)
			return nil
		},
	}
	addClientFlags(cmd)
	cmd.Flags().StringVar(&machine, "machine", "", "only list skills on this machine")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")

	var offset, limit int64
	var readJSON bool
	readCmd := &cobra.Command{
		Use:   "read <machine> <skill> [path]",
		Short: "Read a skill's SKILL.md, file, or subdirectory",
		Args:  cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			p := protocol.SkillReadParams{Skill: args[1], Offset: offset, Limit: limit}
			if len(args) == 3 {
				p.Path = args[2]
			}
			var res protocol.SkillReadResult
			if err := c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(args[0])+"/skills/read", p, &res); err != nil {
				return err
			}
			if readJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			w := cmd.OutOrStdout()
			if res.IsDir {
				for _, f := range res.Files {
					suffix := ""
					if f.Dir {
						suffix = "/"
					}
					fmt.Fprintf(w, "%s%s\n", f.Path, suffix)
				}
				return nil
			}
			fmt.Fprint(w, res.Content)
			if len(res.Content) > 0 && !strings.HasSuffix(res.Content, "\n") {
				fmt.Fprintln(w)
			}
			return nil
		},
	}
	readCmd.Flags().Int64Var(&offset, "offset", 0, "byte offset")
	readCmd.Flags().Int64Var(&limit, "limit", 0, "max bytes to read")
	readCmd.Flags().BoolVar(&readJSON, "json", false, "output JSON")

	var grepPath string
	var regex, caseSensitive, grepJSON bool
	var maxMatches int
	grepCmd := &cobra.Command{
		Use:   "grep <machine> <skill> <pattern>",
		Short: "Search text files inside a skill",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			p := protocol.SkillGrepParams{
				Skill: args[1], Pattern: args[2], Path: grepPath,
				Regex: regex, IgnoreCase: !caseSensitive, MaxMatches: maxMatches,
			}
			var res protocol.SkillGrepResult
			if err := c.do(cmd.Context(), http.MethodPost, "/machines/"+url.PathEscape(args[0])+"/skills/grep", p, &res); err != nil {
				return err
			}
			if grepJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			for _, m := range res.Matches {
				fmt.Fprintf(cmd.OutOrStdout(), "%s:%d: %s\n", m.Path, m.Line, m.Text)
			}
			return nil
		},
	}
	grepCmd.Flags().StringVar(&grepPath, "path", "", "limit search to this path inside the skill")
	grepCmd.Flags().BoolVar(&regex, "regex", false, "treat pattern as a Go regular expression")
	grepCmd.Flags().BoolVarP(&caseSensitive, "case-sensitive", "s", false, "case-sensitive match")
	grepCmd.Flags().IntVar(&maxMatches, "max", 100, "maximum matches")
	grepCmd.Flags().BoolVar(&grepJSON, "json", false, "output JSON")

	cmd.AddCommand(readCmd, grepCmd)
	return cmd
}
