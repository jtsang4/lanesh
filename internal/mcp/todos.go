package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jtsang4/lanesh/internal/files"
	"github.com/jtsang4/lanesh/internal/protocol"
	"github.com/jtsang4/lanesh/internal/store"
)

// Todos is the part of Backend that stores todos and notes.
type Todos interface {
	ListTodos(ctx context.Context, f store.TodoFilter) ([]store.Todo, int, error)
	GetTodo(ctx context.Context, laneID, ref string) (store.Todo, error)
	CreateTodoWithNote(ctx context.Context, laneID string, td store.Todo, actor, noteBody string) (store.Todo, *store.TodoNote, error)
	UpdateTodo(ctx context.Context, laneID, ref string, base int, actor, noteBody string, change func(*store.Todo) error) (store.Todo, *store.TodoNote, error)
	ListTodoNotes(ctx context.Context, todoID string) ([]store.TodoNote, error)
	ActiveTodoCounts(ctx context.Context, laneID string) (map[string]store.TodoCounts, store.TodoCounts, error)
}

// --- get_todo ---

// GetTodoInput fetches one todo by number/id or lists matching todos.
type GetTodoInput struct {
	ID      string `json:"id,omitempty" jsonschema:"number (e.g. 12) or id; omit to list"`
	Section string `json:"section,omitempty" jsonschema:"with id: all|body|notes|meta"`
	Offset  int    `json:"offset,omitempty" jsonschema:"with id: body offset or note idx (<0: tail notes)"`
	Project string `json:"project,omitempty" jsonschema:"project name or \"none\""`
	Status  string `json:"status,omitempty" jsonschema:"active (default)|open|in_progress|blocked|done|canceled|closed|all"`
	Tag     string `json:"tag,omitempty" jsonschema:"filter by tag"`
	Query   string `json:"query,omitempty" jsonschema:"search title, body, tags, or #number"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max items (30, cap 100), notes, or bytes"`
}

func (t *Tools) getTodo(ctx context.Context, c caller, in GetTodoInput) (*text, error) {
	if ref := strings.TrimSpace(in.ID); ref != "" {
		return t.showTodo(ctx, c, ref, in)
	}
	return t.listTodos(ctx, c, in)
}

func (t *Tools) showTodo(ctx context.Context, c caller, ref string, in GetTodoInput) (*text, error) {
	section := strings.ToLower(strings.TrimSpace(in.Section))
	if section == "" {
		section = "all"
	}
	switch section {
	case "all", "body", "notes", "meta":
	default:
		return nil, fmt.Errorf("unknown section %q (want all, body, notes, or meta)", in.Section)
	}

	td, err := t.backend.GetTodo(ctx, c.laneID, ref)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no todo %q in this lane (list active todos with get_todo)", ref)
	}
	if err != nil {
		return nil, err
	}
	var notes []store.TodoNote
	if section != "body" {
		notes, err = t.backend.ListTodoNotes(ctx, td.ID)
		if err != nil {
			return nil, err
		}
	}

	actors := make([]string, 0, 3+len(notes))
	actors = append(actors, td.CreatedBy, td.UpdatedBy, td.ClaimedBy)
	if section == "meta" {
		if len(notes) > 0 {
			actors = append(actors, notes[len(notes)-1].Actor)
		}
	} else {
		for _, n := range notes {
			actors = append(actors, n.Actor)
		}
	}
	names := t.actorNames(ctx, c.laneID, actors)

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
		statusLine += fmt.Sprintf(" (claimed by %s%s)", resolveActor(names, td.ClaimedBy), since)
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
		td.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"), resolveActor(names, td.CreatedBy),
		td.UpdatedAt.UTC().Format("2006-01-02 15:04 UTC"), resolveActor(names, td.UpdatedBy))

	numStr := fmt.Sprint(td.Number)
	switch section {
	case "meta":
		if strings.TrimSpace(td.Body) == "" {
			out.line("Body: empty.")
		} else {
			out.line("Body: %s (read with get_todo(id=%q, section=\"body\")).", size(int64(len(td.Body))), numStr)
		}
		if len(notes) == 0 {
			out.line("Notes: 0.")
		} else {
			last := notes[len(notes)-1]
			out.line("Notes: %d; latest [%s · %s]: %s",
				len(notes), last.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"),
				resolveActor(names, last.Actor),
				shorten(strings.Join(strings.Fields(last.Body), " "), 140))
			out.line("Read notes with get_todo(id=%q, section=\"notes\").", numStr)
		}
	case "body":
		bodyLimit := in.Limit
		if bodyLimit <= 0 {
			bodyLimit = fileReadBudget
		}
		writeTodoBody(&out, td.Body, numStr, in.Offset, bodyLimit)
	case "notes":
		writeTodoNotesRange(&out, numStr, notes, names, in.Offset, in.Limit)
	default: // "all"
		writeTodoAll(&out, numStr, td.Body, notes, names, in.Offset, in.Limit)
	}
	out.line("Update with update_todo(id=%q, ...): old_text/new_text or edits for body, body with revision %d to replace, note to append progress.", numStr, td.Revision)
	return &out, nil
}

func writeTodoBody(out *text, body, numStr string, offset, maxBytes int) {
	if strings.TrimSpace(body) == "" {
		out.line("Body: empty.")
		return
	}
	chunk, start, end := sliceText(body, offset, maxBytes)
	span := ""
	if start > 0 || end < len(body) {
		span = fmt.Sprintf(" (bytes %d-%d of %d)", start, end, len(body))
	}
	out.line("[lanesh] begin body%s", span)
	if chunk != "" {
		out.raw(chunk)
	}
	out.line("[lanesh] end body")
	if end < len(body) {
		out.line("[lanesh] body continues: %d more bytes; read on with get_todo(id=%q, section=\"body\", offset=%d)", len(body)-end, numStr, end)
	}
}

func formatTodoNote(idx, total int, n store.TodoNote, names map[string]string) string {
	return fmt.Sprintf("- [%d/%d · %s · %s] %s",
		idx+1, total,
		n.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"),
		resolveActor(names, n.Actor),
		n.Body)
}

func writeTodoNotesRange(out *text, numStr string, notes []store.TodoNote, names map[string]string, offset, limit int) {
	if len(notes) == 0 {
		out.line("Notes: none.")
		return
	}
	start := offset
	if start < 0 {
		start = max(0, len(notes)+start)
	}
	if start >= len(notes) {
		out.line("Notes (%d): offset=%d is past the end.", len(notes), offset)
		return
	}
	maxCount := len(notes) - start
	if limit > 0 {
		maxCount = min(maxCount, limit)
	}
	budget := max(todoInlineBytes-out.b.Len()-250, 2048)
	var selected []string
	used := 0
	usedTok := out.tokens() + 100
	for end := start; end < start+maxCount; end++ {
		line := formatTodoNote(end, len(notes), notes[end], names)
		cost := len(line) + 1
		tCost := estimateTokens(line)
		if end > start && (used+cost > budget || usedTok+tCost > resultBudget) {
			break
		}
		selected = append(selected, line)
		used += cost
		usedTok += tCost
	}
	end := start + len(selected)
	out.line("Notes (%d-%d of %d):", start+1, end, len(notes))
	for _, line := range selected {
		out.raw(line)
	}
	if start > 0 {
		out.line("[lanesh] %s before index %d; read with get_todo(id=%q, section=\"notes\", offset=0)", plural(start, "earlier note", "earlier notes"), start, numStr)
	}
	if end < len(notes) {
		out.line("[lanesh] %s; continue with get_todo(id=%q, section=\"notes\", offset=%d)", plural(len(notes)-end, "more note", "more notes"), numStr, end)
	}
}

func writeTodoAll(out *text, numStr, body string, notes []store.TodoNote, names map[string]string, offset, limit int) {
	totalBudget := todoInlineBytes
	if limit > 0 {
		totalBudget = limit
	}
	avail := max(totalBudget-out.b.Len()-250, 2048)

	var latestLine string
	notesReserve := 0
	if len(notes) > 0 {
		latestLine = formatTodoNote(len(notes)-1, len(notes), notes[len(notes)-1], names)
		notesReserve = min(len(latestLine)+32, max(avail/3, 1800))
	}
	bodyBudget := avail - notesReserve
	if len(body) <= bodyBudget && offset == 0 {
		writeTodoBody(out, body, numStr, 0, len(body))
	} else {
		writeTodoBody(out, body, numStr, offset, bodyBudget)
	}

	if len(notes) == 0 {
		return
	}
	remBytes := max(totalBudget-out.b.Len()-220, 0)
	var revLines []string
	usedBytes := 0
	usedTok := out.tokens() + 100
	for i := len(notes) - 1; i >= 0; i-- {
		line := latestLine
		if i < len(notes)-1 {
			line = formatTodoNote(i, len(notes), notes[i], names)
		}
		bCost := len(line) + 1
		tCost := estimateTokens(line)
		if len(revLines) > 0 && (usedBytes+bCost > remBytes || usedTok+tCost > resultBudget) {
			break
		}
		// Even the single newest note is truncated only if it would blow the inline ceiling on its own.
		if len(revLines) == 0 && bCost > max(remBytes, 2400) {
			break
		}
		revLines = append(revLines, line)
		usedBytes += bCost
		usedTok += tCost
	}
	start := len(notes) - len(revLines)
	out.line("Notes (%d):", len(notes))
	if len(revLines) == 0 {
		clipped, _, _ := sliceText(latestLine, 0, max(remBytes, 1200))
		out.raw(strings.TrimRight(clipped, "\r\n") + "…")
		out.line("[lanesh] latest note truncated (%d notes total); read with get_todo(id=%q, section=\"notes\", offset=-1)", len(notes), numStr)
		return
	}
	if start > 0 {
		out.line("[lanesh] … %d earlier notes omitted to fit budget; read with get_todo(id=%q, section=\"notes\", offset=0)", start, numStr)
	}
	for i := len(revLines) - 1; i >= 0; i-- {
		out.raw(revLines[i])
	}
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
	var actors []string
	for _, td := range todos {
		if td.Status == store.TodoInProgress && td.ClaimedBy != "" {
			actors = append(actors, td.ClaimedBy)
		}
	}
	names := t.actorNames(ctx, c.laneID, actors)
	out.line("[lanesh] %s (%s) in %s:", plural(total, "todo", "todos"), f.Status, scope)
	showSummary := len(todos) <= 20
	shown := 0
	for _, td := range todos {
		line := formatTodoLine(td, names, showProject)
		if showSummary {
			if sum := td.Summary(); sum != "" {
				line += " — " + shorten(sum, 80)
			}
		}
		if shown > 0 && (out.tokens()+estimateTokens(line) > resultBudget || out.b.Len()+len(line) > todoInlineBytes) {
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

func formatTodoLine(td store.Todo, names map[string]string, showProject bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- #%d [%s", td.Number, td.Status)
	if td.Status == store.TodoInProgress && td.ClaimedBy != "" {
		b.WriteString(" · ")
		b.WriteString(resolveActor(names, td.ClaimedBy))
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
	ID       string                `json:"id,omitempty" jsonschema:"id/number; omit to create"`
	Project  *string               `json:"project,omitempty" jsonschema:"project name (\"\" unassigns)"`
	Title    string                `json:"title,omitempty" jsonschema:"title (required on create)"`
	Status   string                `json:"status,omitempty" jsonschema:"open|in_progress|blocked|done|canceled"`
	Priority string                `json:"priority,omitempty" jsonschema:"high|normal|low"`
	Tags     []string              `json:"tags,omitzero" jsonschema:"replace all tags"`
	OldText  string                `json:"old_text,omitempty" jsonschema:"unique text to replace"`
	NewText  string                `json:"new_text,omitempty" jsonschema:"replacement (or append)"`
	Edits    []protocol.FileEditOp `json:"edits,omitempty" jsonschema:"atomic [{old_text, new_text}]"`
	Body     string                `json:"body,omitempty" jsonschema:"full Markdown (needs revision)"`
	Revision int                   `json:"revision,omitempty" jsonschema:"expected revision"`
	Note     string                `json:"note,omitempty" jsonschema:"append progress note (max 12KB)"`
}

func (t *Tools) updateTodo(ctx context.Context, c caller, in UpdateTodoInput) (*text, error) {
	hasTextEdit := in.OldText != "" || in.NewText != "" || len(in.Edits) > 0
	if in.Body != "" && hasTextEdit {
		return nil, errors.New("use body, or old_text/new_text/edits, not both")
	}
	if len(in.Edits) > 0 && (in.OldText != "" || in.NewText != "") {
		return nil, errors.New("use old_text/new_text, or edits, not both")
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
		if in.OldText != "" || len(in.Edits) > 0 {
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
		created, _, err := t.backend.CreateTodoWithNote(ctx, c.laneID, td, actor, in.Note)
		t.auditTodo(ctx, c, "todo.create", created, nil, err)
		if err != nil {
			return nil, err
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
	var beforeBody, afterBody string
	beforeRev := 0
	updated, addedNote, err := t.backend.UpdateTodo(ctx, c.laneID, ref, in.Revision, actor, in.Note, func(td *store.Todo) error {
		beforeRev = td.Revision
		beforeBody = td.Body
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
			if in.Revision <= 0 {
				return fmt.Errorf("replacing the whole body needs the revision you read (now %d), or use old_text/new_text/edits", td.Revision)
			}
			if in.Body != td.Body {
				td.Body = in.Body
				changed = append(changed, "body replaced")
			}
		case len(in.Edits) > 0:
			nextBody, err := files.ApplyEdits(td.Body, in.Edits, "the body")
			if err != nil {
				return fmt.Errorf("%w (read it again with get_todo)", err)
			}
			if nextBody != td.Body {
				td.Body = nextBody
				changed = append(changed, "body edited")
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
		afterBody = td.Body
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
	if beforeBody != afterBody {
		if diff := files.UnifiedDiff(beforeBody, afterBody, 2, editDiffBytes); diff != "" {
			out.line("[lanesh] begin diff")
			out.raw(diff)
			out.line("[lanesh] end diff")
		}
	}
	if prevClaimer != "" {
		t.writeClaimWarning(ctx, &out, c.laneID, updated.Number, prevClaimer, prevStarted)
	}
	return &out, nil
}

func (t *Tools) writeClaimWarning(ctx context.Context, out *text, laneID string, num int, claimer, since string) {
	who := t.actorName(ctx, laneID, claimer)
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
