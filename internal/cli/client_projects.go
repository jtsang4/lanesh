package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/jtsang4/lanesh/internal/mcp"
)

func newProjectCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "project", Short: "List, read or update shared projects"}
	addClientFlags(cmd)

	var listJSON bool
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List projects in the lane",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			var ps []struct {
				ID        string             `json:"id"`
				Name      string             `json:"name"`
				Summary   string             `json:"summary"`
				Revision  int                `json:"revision"`
				Locations []mcp.LocationView `json:"locations"`
			}
			if err := c.do(cmd.Context(), http.MethodGet, "/projects", nil, &ps); err != nil {
				return err
			}
			if listJSON {
				return printJSON(cmd.OutOrStdout(), ps)
			}
			rows := make([][]string, 0, len(ps))
			for _, p := range ps {
				sum := ellipsis(p.Summary, 69)
				rows = append(rows, []string{p.Name, fmt.Sprintf("r%d", p.Revision), fmt.Sprint(len(p.Locations)), sum})
			}
			table(cmd.OutOrStdout(), "NAME\tREV\tLOCATIONS\tSUMMARY", rows)
			return nil
		},
	}
	listCmd.Flags().BoolVar(&listJSON, "json", false, "output JSON")

	var getJSON bool
	getCmd := &cobra.Command{
		Use:   "get <project>",
		Short: "Show a project's live locations and context",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			var pv struct {
				ID            string             `json:"id"`
				Name          string             `json:"name"`
				Context       string             `json:"context"`
				Revision      int                `json:"revision"`
				UpdatedAt     time.Time          `json:"updated_at"`
				UpdatedByName string             `json:"updated_by_name"`
				Locations     []mcp.LocationView `json:"locations"`
			}
			if err := c.do(cmd.Context(), http.MethodGet, "/projects/"+url.PathEscape(args[0]), nil, &pv); err != nil {
				return err
			}
			if getJSON {
				return printJSON(cmd.OutOrStdout(), pv)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Project: %s (revision %d, updated %s by %s)\n", pv.Name, pv.Revision, pv.UpdatedAt.Local().Format(time.DateTime), pv.UpdatedByName)
			if len(pv.Locations) > 0 {
				fmt.Fprintln(w, "Locations:")
				for _, l := range pv.Locations {
					extra := ""
					if l.Info != nil {
						if l.Info.RealPath != "" && l.Info.RealPath != l.Info.Resolved {
							extra += " -> " + l.Info.RealPath
						}
						if l.Info.Git {
							g := l.Info.Branch
							if l.Info.Commit != "" && !strings.HasPrefix(g, "detached at ") {
								g += " (" + l.Info.Commit + ")"
							}
							extra += " [" + g + "]"
						} else if !l.Info.Exists {
							extra += " [missing]"
						}
					} else if l.Note != "" {
						extra += " [" + l.Note + "]"
					}
					fmt.Fprintf(w, "  - %s:%s%s\n", l.MachineName, l.Path, extra)
				}
			}
			if strings.TrimSpace(pv.Context) != "" {
				fmt.Fprintln(w)
				fmt.Fprintln(w, pv.Context)
			}
			return nil
		},
	}
	getCmd.Flags().BoolVar(&getJSON, "json", false, "output JSON")

	var create, updJSON bool
	var rename, oldText, newText, contextFile string
	var revision int
	var addLocs, removeLocs []string
	updateCmd := &cobra.Command{
		Use:   "update <project>",
		Short: "Create or update a project",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			var fullContext string
			if contextFile != "" {
				raw, err := os.ReadFile(contextFile) //nolint:gosec // User-supplied context file.
				if err != nil {
					return err
				}
				fullContext = string(raw)
			}
			parseLocs := func(specs []string) ([]mcp.LocationInput, error) {
				out := make([]mcp.LocationInput, 0, len(specs))
				for _, s := range specs {
					m, p, ok := splitRemote(s)
					if !ok || p == "" {
						return nil, fmt.Errorf("invalid location %q: expected <machine>:<path>", s)
					}
					out = append(out, mcp.LocationInput{Machine: m, Path: p})
				}
				return out, nil
			}
			add, err := parseLocs(addLocs)
			if err != nil {
				return err
			}
			rem, err := parseLocs(removeLocs)
			if err != nil {
				return err
			}
			in := mcp.UpdateProjectInput{
				Project: args[0], Create: create, Rename: rename,
				OldText: oldText, NewText: newText, Context: fullContext, Revision: revision,
				AddLocations: add, RemoveLocations: rem,
			}
			var res struct {
				Name     string `json:"name"`
				Revision int    `json:"revision"`
			}
			if err := c.do(cmd.Context(), http.MethodPost, "/projects/update", in, &res); err != nil {
				return err
			}
			if updJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "project %q saved as revision %d\n", res.Name, res.Revision)
			return nil
		},
	}
	updateCmd.Flags().BoolVar(&create, "create", false, "create a new project")
	updateCmd.Flags().StringVar(&rename, "rename", "", "rename the project")
	updateCmd.Flags().StringVar(&oldText, "old", "", "context text to replace (must occur once)")
	updateCmd.Flags().StringVar(&newText, "new", "", "replacement text (or text to append when --old is omitted)")
	updateCmd.Flags().StringVar(&contextFile, "context-file", "", "replace whole context from a Markdown file (requires --revision when updating)")
	updateCmd.Flags().IntVar(&revision, "revision", 0, "expected revision number")
	updateCmd.Flags().StringArrayVar(&addLocs, "add-location", nil, "add <machine>:<path> (repeatable)")
	updateCmd.Flags().StringArrayVar(&removeLocs, "remove-location", nil, "remove <machine>:<path> (repeatable)")
	updateCmd.Flags().BoolVar(&updJSON, "json", false, "output JSON")

	cmd.AddCommand(listCmd, getCmd, updateCmd)
	return cmd
}
