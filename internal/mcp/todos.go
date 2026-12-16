package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jtsang4/lanesh/internal/store"
)

// Todos is the part of Backend that stores todos and notes.
type Todos interface {
	ListTodos(ctx context.Context, f store.TodoFilter) ([]store.Todo, int, error)
	GetTodo(ctx context.Context, laneID, ref string) (store.Todo, error)
	CreateTodo(ctx context.Context, laneID string, td store.Todo, actor string) (store.Todo, error)
	UpdateTodo(ctx context.Context, laneID, ref string, base int, actor, noteBody string, change func(*store.Todo) error) (store.Todo, *store.TodoNote, error)
	ListTodoNotes(ctx context.Context, todoID string) ([]store.TodoNote, error)
	ActiveTodoCounts(ctx context.Context, laneID string) (map[string]store.TodoCounts, store.TodoCounts, error)
}

// --- get_todo ---

// GetTodoInput fetches one todo by number/id or lists matching todos.
type GetTodoInput struct {
	ID      string `json:"id,omitempty" jsonschema:"number (e.g. 12) or id; omit to list"`
	Project string `json:"project,omitempty" jsonschema:"project name, or none for unassigned"`
	Status  string `json:"status,omitempty" jsonschema:"active (default), open, in_progress, blocked, done, canceled, closed, or all"`
	Tag     string `json:"tag,omitempty" jsonschema:"filter by tag"`
	Query   string `json:"query,omitempty" jsonschema:"search title, body, tags, or #number"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max items (default 30, max 100)"`
}

func (t *Tools) getTodo(ctx context.Context, c caller, in GetTodoInput) (*text, error) {
	if ref := strings.TrimSpace(in.ID); ref != "" {
		return t.showTodo(ctx, c, ref)
	}
	return t.listTodos(ctx, c, in)
}

func (t *Tools) showTodo(ctx context.Context, c caller, ref string) (*text, error) {
	td, err := t.backend.GetTodo(ctx, c.laneID, ref)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no todo %q in this lane (list active todos with get_todo)", ref)
	}
	if err != nil {
		return nil, err
	}
	notes, err := t.backend.ListTodoNotes(ctx, td.ID)
	if err != nil {
		return nil, err
	}
	var out text
	out.line("[lanesh] todo #%d %q (revision %d)", td.Number, td.Title, td.Revision)
	if td.ProjectName != "" {
		out.line("Project: %s", td.ProjectName)
	} else {
		out.line("Project: none (lane inbox)")
	}
	statusLine := td.Status
	if td.Status == store.TodoInProgress && td.ClaimedBy != "" {
		since := ""
		if td.StartedAt != nil {
			since = " since " + td.StartedAt.UTC().Format("2006-01-02 15:04 UTC")
		}
		statusLine += fmt.Sprintf(" (claimed by %s%s)", t.backend.ActorName(ctx, c.laneID, td.ClaimedBy), since)
	}
	if td.CompletedAt != nil && (td.Status == store.TodoDone || td.Status == store.TodoCanceled) {
		statusLine += " (" + td.CompletedAt.UTC().Format("2006-01-02 15:04 UTC") + ")"
	}
	out.line("Status: %s; Priority: %s", statusLine, td.Priority)
	if len(td.Tags) > 0 {
		out.line("Tags: %s", strings.Join(td.Tags, ", "))
	}
	if td.ChecklistTotal > 0 {
		out.line("Checklist: %d/%d done", td.ChecklistDone, td.ChecklistTotal)
	}
	out.line("Created: %s by %s; Updated: %s by %s",
		td.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"), t.backend.ActorName(ctx, c.laneID, td.CreatedBy),
		td.UpdatedAt.UTC().Format("2006-01-02 15:04 UTC"), t.backend.ActorName(ctx, c.laneID, td.UpdatedBy))

	if strings.TrimSpace(td.Body) == "" {
		out.line("Body: empty.")
	} else {
		out.line("[lanesh] begin body")
		out.raw(td.Body)
		out.line("[lanesh] end body")
	}

	if len(notes) > 0 {
		// Fit newest notes within resultBudget.
		rendered := make([]string, len(notes))
		for i, n := range notes {
			rendered[i] = fmt.Sprintf("- [%s · %s] %s",
				n.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"),
				t.backend.ActorName(ctx, c.laneID, n.Actor),
				n.Body)
		}
		start := len(rendered)
		used := out.tokens() + 100
		for start > 0 {
			cost := estimateTokens(rendered[start-1])
			if start < len(rendered) && used+cost > resultBudget {
				break
			}
			used += cost
			start--
		}
		out.line("Notes (%d):", len(notes))
		if start > 0 {
			out.line("[lanesh] … %d earlier notes omitted to fit budget", start)
		}
		for _, line := range rendered[start:] {
			out.raw(line)
		}
	}
	out.line("Update with update_todo(id=%q, ...): old_text/new_text for body edits, body with revision %d to replace, note to append progress, status to transition.", fmt.Sprint(td.Number), td.Revision)
	return &out, nil
}

func (t *Tools) listTodos(ctx context.Context, c caller, in GetTodoInput) (*text, error) {
	f := store.TodoFilter{
		LaneID: c.laneID,
		Status: cmp.Or(strings.TrimSpace(in.Status), store.TodoFilterActive),
		Tag:    in.Tag,
		Query:  in.Query,
		Limit:  in.Limit,
	}
	if f.Limit <= 0 {
		f.Limit = 30
	}
	if f.Limit > 100 {
		f.Limit = 100
	}
	scope := "this lane"
	showProject := true
	if proj := strings.TrimSpace(in.Project); proj != "" {
		switch strings.ToLower(proj) {
		case "none", "unassigned", "inbox":
			f.ProjectID = store.TodoProjectNone
			scope = "lane inbox (unassigned)"
			showProject = false
		default:
			p, err := t.backend.GetProject(ctx, c.laneID, proj)
			if errors.Is(err, store.ErrNotFound) {
				return nil, t.unknownProject(ctx, c, proj)
			}
			if err != nil {
				return nil, err
			}
			f.ProjectID = p.ID
			scope = fmt.Sprintf("project %q", p.Name)
			showProject = false
		}
	}
	todos, total, err := t.backend.ListTodos(ctx, f)
	if err != nil {
		return nil, err
	}
	var out text
	if len(todos) == 0 {
		out.line("[lanesh] no %s todos in %s. Create one with update_todo.", f.Status, scope)
		return &out, nil
	}
	out.line("[lanesh] %s (%s) in %s:", plural(total, "todo", "todos"), f.Status, scope)
	shown := 0
	for _, td := range todos {
		line := t.formatTodoLine(ctx, c.laneID, td, showProject)
		if shown > 0 && out.tokens()+estimateTokens(line) > resultBudget {
			break
		}
		out.raw(line)
		shown++
	}
	if rest := total - shown; rest > 0 {
		out.line("[lanesh] … %d more not shown; narrow with project, status, tag, or query, or raise limit.", rest)
	}
	out.line("Read full body and notes with get_todo(id=%q).", fmt.Sprint(todos[0].Number))
	return &out, nil
}

func (t *Tools) formatTodoLine(ctx context.Context, laneID string, td store.Todo, showProject bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- #%d [%s", td.Number, td.Status)
	if td.Status == store.TodoInProgress && td.ClaimedBy != "" {
		b.WriteString(" · ")
		b.WriteString(t.backend.ActorName(ctx, laneID, td.ClaimedBy))
	}
	b.WriteByte(']')
	if td.Priority != "" && td.Priority != store.PriorityNormal {
		fmt.Fprintf(&b, " [%s]", td.Priority)
	}
	if showProject && td.ProjectName != "" {
		fmt.Fprintf(&b, " %s:", td.ProjectName)
	}
	b.WriteByte(' ')
	b.WriteString(td.Title)
	if td.ChecklistTotal > 0 {
		fmt.Fprintf(&b, " (%d/%d)", td.ChecklistDone, td.ChecklistTotal)
	}
	for _, tag := range td.Tags {
		b.WriteString(" #")
		b.WriteString(tag)
	}
	if td.NoteCount > 0 {
		fmt.Fprintf(&b, " (%s)", plural(td.NoteCount, "note", "notes"))
	}
	return b.String()
}

// --- update_todo ---

// UpdateTodoInput creates or updates a todo and/or appends a progress note.
type UpdateTodoInput struct {
	ID       string   `json:"id,omitempty" jsonschema:"number or id; omit to create"`
	Project  *string  `json:"project,omitempty" jsonschema:"project name (empty string unassigns)"`
	Title    string   `json:"title,omitempty" jsonschema:"title (required on create)"`
	Status   string   `json:"status,omitempty" jsonschema:"open, in_progress, blocked, done, or canceled"`
	Priority string   `json:"priority,omitempty" jsonschema:"high, normal, or low"`
	Tags     []string `json:"tags,omitempty" jsonschema:"replace all tags"`
	OldText  string   `json:"old_text,omitempty" jsonschema:"unique body text to replace"`
	NewText  string   `json:"new_text,omitempty" jsonschema:"replacement (or append to body)"`
	Body     string   `json:"body,omitempty" jsonschema:"full Markdown body (needs revision on update)"`
	Revision int      `json:"revision,omitempty" jsonschema:"expected revision"`
	Note     string   `json:"note,omitempty" jsonschema:"append progress, handoff, or closing note"`
}

func (t *Tools) updateTodo(ctx context.Context, c caller, in UpdateTodoInput) (*text, error) {
	if in.Body != "" && (in.OldText != "" || in.NewText != "") {
		return nil, errors.New("use body, or old_text/new_text, not both")
	}
	ref := strings.TrimSpace(in.ID)
	actor := c.keyID

	// Resolve target project up front (UpdateTodo callbacks must not query the store).
	var projectID string
	projectSet := false
	if in.Project != nil {
		projectSet = true
		proj := strings.TrimSpace(*in.Project)
		if proj != "" && !strings.EqualFold(proj, "none") {
			p, err := t.backend.GetProject(ctx, c.laneID, proj)
			if errors.Is(err, store.ErrNotFound) {
				return nil, t.unknownProject(ctx, c, proj)
			}
			if err != nil {
				return nil, err
			}
			projectID = p.ID
		}
	}

	var out text
	if ref == "" {
		if in.OldText != "" {
			return nil, errors.New("a new todo has no body to replace; pass body or new_text")
		}
		td := store.Todo{
			ProjectID: projectID,
			Title:     in.Title,
			Body:      in.Body + in.NewText,
			Status:    strings.TrimSpace(strings.ToLower(in.Status)),
			Priority:  strings.TrimSpace(strings.ToLower(in.Priority)),
			Tags:      in.Tags,
		}
		created, err := t.backend.CreateTodo(ctx, c.laneID, td, actor)
		t.auditTodo(ctx, c, "todo.create", created, nil, err)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Note) != "" {
			if updated, _, nerr := t.backend.UpdateTodo(ctx, c.laneID, created.ID, 0, actor, in.Note, nil); nerr == nil {
				created = updated
			} else {
				return nil, nerr
			}
		}
		where := "lane inbox"
		if created.ProjectName != "" {
			where = fmt.Sprintf("project %q", created.ProjectName)
		}
		out.line("[lanesh] created todo #%d in %s (revision 1): %s", created.Number, where, created.Title)
		if strings.TrimSpace(created.Body) == "" {
			out.line("Tip: add goal, relevant file/machine context, and a - [ ] checklist with update_todo(id=%q, new_text=...) so a future session can pick it up cold.", fmt.Sprint(created.Number))
		}
		return &out, nil
	}

	var changed []string
	var prevClaimer string
	var prevStarted string
	beforeRev := 0
	updated, addedNote, err := t.backend.UpdateTodo(ctx, c.laneID, ref, in.Revision, actor, in.Note, func(td *store.Todo) error {
		beforeRev = td.Revision
		changed = changed[:0]
		prevClaimer, prevStarted = "", ""
		if td.Status == store.TodoInProgress && td.ClaimedBy != "" && td.ClaimedBy != actor {
			prevClaimer = td.ClaimedBy
			if td.StartedAt != nil {
				prevStarted = td.StartedAt.UTC().Format("2006-01-02 15:04 UTC")
			}
		}
		if projectSet && td.ProjectID != projectID {
			td.ProjectID = projectID
			changed = append(changed, "project")
		}
		if title := strings.TrimSpace(in.Title); title != "" && title != td.Title {
			td.Title = title
			changed = append(changed, "title")
		}
		if status := strings.TrimSpace(strings.ToLower(in.Status)); status != "" && status != td.Status {
			changed = append(changed, fmt.Sprintf("status %s -> %s", td.Status, status))
			td.Status = status
		}
		if prio := strings.TrimSpace(strings.ToLower(in.Priority)); prio != "" && prio != td.Priority {
			changed = append(changed, fmt.Sprintf("priority %s -> %s", td.Priority, prio))
			td.Priority = prio
		}
		if in.Tags != nil {
			norm, err := store.NormalizeTags(in.Tags)
			if err != nil {
				return err
			}
			if !slices.Equal(norm, td.Tags) {
				td.Tags = norm
				changed = append(changed, "tags")
			}
		}
		switch {
		case in.Body != "":
			if in.Revision == 0 {
				return fmt.Errorf("replacing the whole body needs the revision you read (now %d), or use old_text/new_text", td.Revision)
			}
			if in.Body != td.Body {
				td.Body = in.Body
				changed = append(changed, "body replaced")
			}
		case in.OldText != "":
			n := strings.Count(td.Body, in.OldText)
			if n != 1 {
				return fmt.Errorf("old_text occurs %d times in the body; it must occur exactly once (read it again with get_todo)", n)
			}
			nextBody := strings.Replace(td.Body, in.OldText, in.NewText, 1)
			if nextBody != td.Body {
				td.Body = nextBody
				changed = append(changed, "body edited")
			}
		case in.NewText != "":
			if td.Body != "" && !strings.HasSuffix(td.Body, "\n") {
				td.Body += "\n"
			}
			td.Body += in.NewText
			changed = append(changed, "body appended")
		}
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no todo %q in this lane", ref)
	}
	if err != nil {
		t.auditTodo(ctx, c, "todo.update", updated, changed, err)
		if errors.Is(err, store.ErrTodoStale) {
			return nil, fmt.Errorf("%w; read it again with get_todo(id=%q) and redo your change", err, ref)
		}
		return nil, err
	}

	if addedNote != nil {
		changed = append(changed, "note added")
	}
	if updated.Revision == beforeRev && addedNote == nil {
		out.line("[lanesh] todo #%d unchanged (revision %d).", updated.Number, updated.Revision)
		if prevClaimer != "" {
			t.writeClaimWarning(ctx, &out, c.laneID, updated.Number, prevClaimer, prevStarted)
		}
		return &out, nil
	}

	action := "todo.update"
	if updated.Revision == beforeRev && addedNote != nil {
		action = "todo.note"
	}
	t.auditTodo(ctx, c, action, updated, changed, nil)
	out.line("[lanesh] todo #%d saved (revision %d): %s.", updated.Number, updated.Revision, strings.Join(changed, ", "))
	if prevClaimer != "" {
		t.writeClaimWarning(ctx, &out, c.laneID, updated.Number, prevClaimer, prevStarted)
	}
	return &out, nil
}

func (t *Tools) writeClaimWarning(ctx context.Context, out *text, laneID string, num int, claimer, since string) {
	who := t.backend.ActorName(ctx, laneID, claimer)
	if since != "" {
		out.line("Note: todo #%d was already in_progress (claimed by %s since %s). Check its notes with get_todo(id=%q) to avoid duplicating work.", num, who, since, fmt.Sprint(num))
	} else {
		out.line("Note: todo #%d was already in_progress (claimed by %s). Check its notes with get_todo(id=%q) to avoid duplicating work.", num, who, fmt.Sprint(num))
	}
}

func (t *Tools) auditTodo(ctx context.Context, c caller, action string, td store.Todo, changed []string, err error) {
	detail := map[string]any{}
	if td.Number > 0 {
		detail["number"] = td.Number
	}
	if td.ProjectName != "" {
		detail["project"] = td.ProjectName
	}
	if td.Title != "" {
		detail["title"] = td.Title
	}
	if td.Revision > 0 {
		detail["revision"] = td.Revision
	}
	if len(changed) > 0 {
		detail["changes"] = strings.Join(changed, ", ")
	}
	t.audit(ctx, c, action, Machine{}, detail, err)
}
