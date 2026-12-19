package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/jtsang4/lanesh/internal/mcp"
	"github.com/jtsang4/lanesh/internal/server"
	"github.com/jtsang4/lanesh/internal/store"
)

func newTodoCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "todo",
		Aliases: []string{"todos"},
		Short:   "List, create, read, or update shared todos",
	}
	addClientFlags(cmd)

	cmd.AddCommand(
		newTodoListCmd(),
		newTodoAddCmd(),
		newTodoShowCmd(),
		newTodoUpdateCmd(),
		newTodoTransitionCmd("start", store.TodoInProgress, "Mark a todo as in_progress"),
		newTodoTransitionCmd("block", store.TodoBlocked, "Mark a todo as blocked"),
		newTodoTransitionCmd("done", store.TodoDone, "Mark a todo as done"),
		newTodoTransitionCmd("cancel", store.TodoCanceled, "Mark a todo as canceled"),
		newTodoTransitionCmd("reopen", store.TodoOpen, "Reopen a todo as open"),
		newTodoNoteCmd(),
	)
	return cmd
}

func newTodoListCmd() *cobra.Command {
	var project, status, priority, tag, query, sortBy string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List todos in the lane",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if project != "" {
				q.Set("project", project)
			}
			if status != "" {
				q.Set("status", status)
			}
			if priority != "" {
				q.Set("priority", priority)
			}
			if tag != "" {
				q.Set("tag", tag)
			}
			if query != "" {
				q.Set("q", query)
			}
			if sortBy != "" {
				q.Set("sort", sortBy)
			}
			if limit > 0 {
				q.Set("limit", fmt.Sprint(limit))
			}
			path := "/todos"
			if enc := q.Encode(); enc != "" {
				path += "?" + enc
			}
			var todos []server.TodoView
			if err := c.do(cmd.Context(), http.MethodGet, path, nil, &todos); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), todos)
			}
			if len(todos) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No matching todos.")
				return nil
			}
			rows := make([][]string, 0, len(todos))
			for _, td := range todos {
				st := td.Status
				if td.Status == store.TodoInProgress && td.ClaimedByName != "" {
					st += " (" + td.ClaimedByName + ")"
				}
				proj := td.ProjectName
				if proj == "" {
					proj = "-"
				}
				title := td.Title
				if td.ChecklistTotal > 0 {
					title += fmt.Sprintf(" [%d/%d]", td.ChecklistDone, td.ChecklistTotal)
				}
				if len(td.Tags) > 0 {
					title += " #" + strings.Join(td.Tags, " #")
				}
				rows = append(rows, []string{
					fmt.Sprintf("#%d", td.Number),
					st,
					td.Priority,
					proj,
					title,
				})
			}
			table(cmd.OutOrStdout(), "ID\tSTATUS\tPRIO\tPROJECT\tTITLE", rows)
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "filter by project name (or 'none' for inbox)")
	cmd.Flags().StringVar(&status, "status", "active", "active, open, in_progress, blocked, done, canceled, closed, or all")
	cmd.Flags().StringVar(&priority, "priority", "", "filter by priority: high, normal, or low")
	cmd.Flags().StringVar(&tag, "tag", "", "filter by tag")
	cmd.Flags().StringVarP(&query, "query", "q", "", "substring search")
	cmd.Flags().StringVar(&sortBy, "sort", "", "sort order: default, updated, or newest")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum todos to show")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newTodoAddCmd() *cobra.Command {
	var project, priority, status, body, bodyFile, note string
	var tags []string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "add <title>",
		Short: "Create a new todo",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			if bodyFile != "" {
				raw, err := os.ReadFile(bodyFile) //nolint:gosec // User-supplied body file.
				if err != nil {
					return err
				}
				body = string(raw)
			}
			in := mcp.UpdateTodoInput{
				Title:    args[0],
				Status:   status,
				Priority: priority,
				Tags:     tags,
				Body:     body,
				Note:     note,
			}
			if project != "" {
				p := project
				in.Project = &p
			}
			var res server.TodoDetailView
			if err := c.do(cmd.Context(), http.MethodPost, "/todos/update", in, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			where := "lane inbox"
			if res.ProjectName != "" {
				where = res.ProjectName
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created todo #%d (%s): %s\n", res.Number, where, res.Title)
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "project name (omit for lane inbox)")
	cmd.Flags().StringVarP(&priority, "priority", "p", "", "high, normal, or low")
	cmd.Flags().StringVar(&status, "status", "", "initial status (default open)")
	cmd.Flags().StringArrayVarP(&tags, "tag", "t", nil, "tag (repeatable)")
	cmd.Flags().StringVar(&body, "body", "", "Markdown body")
	cmd.Flags().StringVar(&bodyFile, "body-file", "", "read Markdown body from file")
	cmd.Flags().StringVar(&note, "note", "", "initial progress note")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newTodoShowCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "show <number>",
		Aliases: []string{"get"},
		Short:   "Show a todo's details, body, and progress notes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			ref := strings.TrimPrefix(strings.TrimSpace(args[0]), "#")
			var td server.TodoDetailView
			if err := c.do(cmd.Context(), http.MethodGet, "/todos/"+url.PathEscape(ref), nil, &td); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), td)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "#%d %s (revision %d)\n", td.Number, td.Title, td.Revision)
			proj := td.ProjectName
			if proj == "" {
				proj = "none (lane inbox)"
			}
			st := td.Status
			if td.Status == store.TodoInProgress && td.ClaimedByName != "" {
				st += " (claimed by " + td.ClaimedByName + ")"
			}
			fmt.Fprintf(w, "Project:  %s\nStatus:   %s\nPriority: %s\n", proj, st, td.Priority)
			if len(td.Tags) > 0 {
				fmt.Fprintf(w, "Tags:     %s\n", strings.Join(td.Tags, ", "))
			}
			if td.ChecklistTotal > 0 {
				fmt.Fprintf(w, "Progress: %d/%d checklist items\n", td.ChecklistDone, td.ChecklistTotal)
			}
			fmt.Fprintf(w, "Updated:  %s by %s\n", td.UpdatedAt.Local().Format(time.DateTime), td.UpdatedByName)
			if strings.TrimSpace(td.Body) != "" {
				fmt.Fprintln(w)
				fmt.Fprintln(w, td.Body)
			}
			if len(td.Notes) > 0 {
				fmt.Fprintf(w, "\nNotes (%d):\n", len(td.Notes))
				for _, n := range td.Notes {
					fmt.Fprintf(w, "  - [%s · %s] %s\n", n.CreatedAt.Local().Format(time.DateTime), n.ActorName, n.Body)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newTodoUpdateCmd() *cobra.Command {
	var project, title, status, priority, oldText, newText, bodyFile, note string
	var tags []string
	var clearTags, asJSON bool
	var revision int
	cmd := &cobra.Command{
		Use:   "update <number>",
		Short: "Update a todo's fields, body, or notes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			var fullBody string
			if bodyFile != "" {
				raw, err := os.ReadFile(bodyFile) //nolint:gosec // User-supplied body file.
				if err != nil {
					return err
				}
				fullBody = string(raw)
			}
			in := mcp.UpdateTodoInput{
				ID:       strings.TrimPrefix(strings.TrimSpace(args[0]), "#"),
				Title:    title,
				Status:   status,
				Priority: priority,
				OldText:  oldText,
				NewText:  newText,
				Body:     fullBody,
				Revision: revision,
				Note:     note,
			}
			if cmd.Flags().Changed("project") {
				p := project
				in.Project = &p
			}
			if clearTags {
				in.Tags = []string{}
			} else if cmd.Flags().Changed("tag") {
				in.Tags = tags
			}
			var res server.TodoDetailView
			if err := c.do(cmd.Context(), http.MethodPost, "/todos/update", in, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "todo #%d saved (revision %d, status %s)\n", res.Number, res.Revision, res.Status)
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "move to project name (empty or 'none' unassigns)")
	cmd.Flags().StringVar(&title, "title", "", "new title")
	cmd.Flags().StringVar(&status, "status", "", "open, in_progress, blocked, done, or canceled")
	cmd.Flags().StringVarP(&priority, "priority", "p", "", "high, normal, or low")
	cmd.Flags().StringArrayVarP(&tags, "tag", "t", nil, "replace tags (repeatable)")
	cmd.Flags().BoolVar(&clearTags, "clear-tags", false, "remove all tags")
	cmd.Flags().StringVar(&oldText, "old", "", "body text to replace (must occur once)")
	cmd.Flags().StringVar(&newText, "new", "", "replacement text (or append when --old is omitted)")
	cmd.Flags().StringVar(&bodyFile, "body-file", "", "replace whole body from file (requires --revision)")
	cmd.Flags().IntVar(&revision, "revision", 0, "expected revision")
	cmd.Flags().StringVar(&note, "note", "", "append a progress note")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newTodoTransitionCmd(use, status, short string) *cobra.Command {
	var note string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   use + " <number>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := loadClient()
			if err != nil {
				return err
			}
			in := mcp.UpdateTodoInput{
				ID:     strings.TrimPrefix(strings.TrimSpace(args[0]), "#"),
				Status: status,
				Note:   note,
			}
			var res server.TodoDetailView
			if err := c.do(cmd.Context(), http.MethodPost, "/todos/update", in, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "todo #%d -> %s\n", res.Number, res.Status)
			return nil
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "optional note recorded with the transition")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func newTodoNoteCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "note <number> [text]",
		Short: "Append a progress or handoff note to a todo",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			var body string
			if len(args) == 2 {
				body = args[1]
			} else {
				raw, err := io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return err
				}
				body = string(raw)
			}
			if strings.TrimSpace(body) == "" {
				return errors.New("note body is empty")
			}
			c, err := loadClient()
			if err != nil {
				return err
			}
			in := mcp.UpdateTodoInput{
				ID:   strings.TrimPrefix(strings.TrimSpace(args[0]), "#"),
				Note: body,
			}
			var res server.TodoDetailView
			if err := c.do(cmd.Context(), http.MethodPost, "/todos/update", in, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "note added to todo #%d (%d total)\n", res.Number, len(res.Notes))
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}
