package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jtsang4/lanesh/internal/files"
	"github.com/jtsang4/lanesh/internal/mcp"
	"github.com/jtsang4/lanesh/internal/store"
)

// --- MCP backend ---

func (b backend) ListTodos(ctx context.Context, f store.TodoFilter) ([]store.Todo, int, error) {
	return b.s.store.ListTodos(ctx, f)
}

func (b backend) GetTodo(ctx context.Context, laneID, ref string) (store.Todo, error) {
	return b.s.store.GetTodo(ctx, laneID, ref)
}

func (b backend) CreateTodo(ctx context.Context, laneID string, td store.Todo, actor string) (store.Todo, error) {
	return b.s.store.CreateTodo(ctx, laneID, td, actor)
}

func (b backend) CreateTodoWithNote(ctx context.Context, laneID string, td store.Todo, actor, noteBody string) (store.Todo, *store.TodoNote, error) {
	return b.s.store.CreateTodoWithNote(ctx, laneID, td, actor, noteBody)
}

func (b backend) UpdateTodo(ctx context.Context, laneID, ref string, base int, actor, noteBody string, change func(*store.Todo) error) (store.Todo, *store.TodoNote, error) {
	return b.s.store.UpdateTodo(ctx, laneID, ref, base, actor, noteBody, change)
}

func (b backend) ListTodoNotes(ctx context.Context, todoID string) ([]store.TodoNote, error) {
	return b.s.store.ListTodoNotes(ctx, todoID)
}

func (b backend) ActiveTodoCounts(ctx context.Context, laneID string) (map[string]store.TodoCounts, store.TodoCounts, error) {
	return b.s.store.ActiveTodoCounts(ctx, laneID)
}

// --- shared views ---

// TodoView is a todo enriched with display names for its actors.
type TodoView struct {
	store.Todo
	CreatedByName string `json:"created_by_name"`
	UpdatedByName string `json:"updated_by_name"`
	ClaimedByName string `json:"claimed_by_name,omitempty"`
}

// TodoNoteView is a progress note with its author's display name.
type TodoNoteView struct {
	store.TodoNote
	ActorName string `json:"actor_name"`
}

// TodoDetailView is a todo together with its chronological progress notes.
type TodoDetailView struct {
	TodoView
	Notes []TodoNoteView `json:"notes"`
}

// TodoRevisionView is a kept title/body revision with its author's display name.
type TodoRevisionView struct {
	store.TodoRevision
	UpdatedByName string `json:"updated_by_name"`
}

func (s *Server) actorNamesMap(ctx context.Context, laneID string, actors []string) map[string]string {
	var keyIDs []string
	for _, a := range actors {
		if a != "" && a != "admin" {
			keyIDs = append(keyIDs, a)
		}
	}
	names, _ := s.store.KeyNames(ctx, laneID, unique(keyIDs))
	return names
}

func resolveActorName(names map[string]string, actor string) string {
	if actor == "" || actor == "admin" {
		return "admin"
	}
	if n := names[actor]; n != "" {
		return n
	}
	return actor
}

func normalizeTodoTimes(td store.Todo) store.Todo {
	td.CreatedAt = td.CreatedAt.UTC()
	td.UpdatedAt = td.UpdatedAt.UTC()
	if td.StartedAt != nil {
		t := td.StartedAt.UTC()
		td.StartedAt = &t
	}
	if td.CompletedAt != nil {
		t := td.CompletedAt.UTC()
		td.CompletedAt = &t
	}
	return td
}

func (s *Server) todoViews(ctx context.Context, laneID string, list []store.Todo) []TodoView {
	actors := make([]string, 0, len(list)*3)
	for _, td := range list {
		actors = append(actors, td.CreatedBy, td.UpdatedBy, td.ClaimedBy)
	}
	names := s.actorNamesMap(ctx, laneID, actors)
	out := make([]TodoView, len(list))
	for i, td := range list {
		td = normalizeTodoTimes(td)
		v := TodoView{
			Todo:          td,
			CreatedByName: resolveActorName(names, td.CreatedBy),
			UpdatedByName: resolveActorName(names, td.UpdatedBy),
		}
		if td.ClaimedBy != "" {
			v.ClaimedByName = resolveActorName(names, td.ClaimedBy)
		}
		out[i] = v
	}
	return out
}

func (s *Server) todoDetailView(ctx context.Context, td store.Todo) (TodoDetailView, error) {
	notes, err := s.store.ListTodoNotes(ctx, td.ID)
	if err != nil {
		return TodoDetailView{}, err
	}
	actors := make([]string, 0, 3+len(notes))
	actors = append(actors, td.CreatedBy, td.UpdatedBy, td.ClaimedBy)
	for _, n := range notes {
		actors = append(actors, n.Actor)
	}
	names := s.actorNamesMap(ctx, td.LaneID, actors)
	td = normalizeTodoTimes(td)
	v := TodoView{
		Todo:          td,
		CreatedByName: resolveActorName(names, td.CreatedBy),
		UpdatedByName: resolveActorName(names, td.UpdatedBy),
	}
	if td.ClaimedBy != "" {
		v.ClaimedByName = resolveActorName(names, td.ClaimedBy)
	}
	nv := make([]TodoNoteView, len(notes))
	for i, n := range notes {
		n.CreatedAt = n.CreatedAt.UTC()
		nv[i] = TodoNoteView{TodoNote: n, ActorName: resolveActorName(names, n.Actor)}
	}
	return TodoDetailView{TodoView: v, Notes: nv}, nil
}

func (s *Server) parseTodoFilter(ctx context.Context, laneID string, r *http.Request) (store.TodoFilter, error) {
	q := r.URL.Query()
	f := store.TodoFilter{
		LaneID:   laneID,
		Status:   strings.TrimSpace(q.Get("status")),
		Priority: strings.TrimSpace(q.Get("priority")),
		Tag:      strings.TrimSpace(q.Get("tag")),
		Query:    strings.TrimSpace(q.Get("q")),
		Sort:     strings.TrimSpace(q.Get("sort")),
	}
	if proj := strings.TrimSpace(q.Get("project")); proj != "" {
		switch strings.ToLower(proj) {
		case "none", "unassigned", "inbox", store.TodoProjectNone:
			f.ProjectID = store.TodoProjectNone
		default:
			p, err := s.store.GetProject(ctx, laneID, proj)
			if err != nil {
				return f, err
			}
			f.ProjectID = p.ID
		}
	}
	if rawLimit := q.Get("limit"); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 0 {
			return f, errors.New("limit must be a non-negative integer")
		}
		if n == 0 {
			f.CountOnly = true
		} else {
			f.Limit = min(n, 200)
		}
	}
	if rawOffset := q.Get("offset"); rawOffset != "" {
		n, err := strconv.Atoi(rawOffset)
		if err != nil || n < 0 {
			return f, errors.New("offset must be a non-negative integer")
		}
		f.Offset = n
	}
	return f, nil
}

func (s *Server) todoErr(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "todo not found")
	case errors.Is(err, store.ErrTodoStale):
		writeError(w, http.StatusConflict, "%v", err)
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, "%v", err)
	default:
		writeError(w, http.StatusBadRequest, "%v", err)
	}
	return false
}

func (s *Server) resolveProjectRef(ctx context.Context, laneID, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.EqualFold(ref, "none") {
		return "", nil
	}
	p, err := s.store.GetProject(ctx, laneID, ref)
	if err != nil {
		return "", err
	}
	return p.ID, nil
}

func todoAuditDetail(td store.Todo, changed []string) map[string]any {
	d := map[string]any{}
	if td.Number > 0 {
		d["number"] = td.Number
	}
	if td.ProjectName != "" {
		d["project"] = td.ProjectName
	}
	if td.Title != "" {
		d["title"] = td.Title
	}
	if td.Revision > 0 {
		d["revision"] = td.Revision
	}
	if len(changed) > 0 {
		d["changes"] = strings.Join(changed, ", ")
	}
	return d
}

// --- Admin API ---

type todoBody struct {
	ProjectID    *string   `json:"project_id"`
	Project      *string   `json:"project"`
	Title        *string   `json:"title"`
	Body         *string   `json:"body"`
	Status       *string   `json:"status"`
	Priority     *string   `json:"priority"`
	Tags         *[]string `json:"tags"`
	Note         string    `json:"note"`
	BaseRevision int       `json:"base_revision"`
}

func (s *Server) apiListTodos(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	f, err := s.parseTodoFilter(r.Context(), l.ID, r)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "project not found")
			return
		}
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	todos, total, err := s.store.ListTodos(r.Context(), f)
	if err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, s.todoViews(r.Context(), l.ID, todos))
}

func (s *Server) apiCreateTodo(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	var body todoBody
	if !decode(w, r, &body) {
		return
	}
	var projectID string
	projRef := body.ProjectID
	if projRef == nil {
		projRef = body.Project
	}
	if projRef != nil {
		var err error
		projectID, err = s.resolveProjectRef(r.Context(), l.ID, *projRef)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusBadRequest, "project not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "%v", err)
			return
		}
	}
	td := store.Todo{ProjectID: projectID}
	if body.Title != nil {
		td.Title = *body.Title
	}
	if body.Body != nil {
		td.Body = *body.Body
	}
	if body.Status != nil {
		td.Status = strings.ToLower(strings.TrimSpace(*body.Status))
	}
	if body.Priority != nil {
		td.Priority = strings.ToLower(strings.TrimSpace(*body.Priority))
	}
	if body.Tags != nil {
		td.Tags = *body.Tags
	}
	created, _, err := s.store.CreateTodoWithNote(r.Context(), l.ID, td, "admin", body.Note)
	if !s.todoErr(w, err) {
		return
	}
	s.audit(r.Context(), store.AuditEntry{
		LaneID: l.ID, Actor: "admin", Action: "todo.create",
		Detail: todoAuditDetail(created, nil), Result: "ok",
	})
	detail, err := s.todoDetailView(r.Context(), created)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	writeJSON(w, http.StatusCreated, detail)
}

func (s *Server) apiGetTodo(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	td, err := s.store.GetTodo(r.Context(), l.ID, r.PathValue("todo"))
	if !s.todoErr(w, err) {
		return
	}
	detail, err := s.todoDetailView(r.Context(), td)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) apiUpdateTodo(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	var body todoBody
	if !decode(w, r, &body) {
		return
	}
	var projectID string
	projectSet := false
	projRef := body.ProjectID
	if projRef == nil {
		projRef = body.Project
	}
	if projRef != nil {
		projectSet = true
		var err error
		projectID, err = s.resolveProjectRef(r.Context(), l.ID, *projRef)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusBadRequest, "project not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "%v", err)
			return
		}
	}

	var changed []string
	beforeRev := 0
	td, addedNote, err := s.store.UpdateTodo(r.Context(), l.ID, r.PathValue("todo"), body.BaseRevision, "admin", body.Note, func(t *store.Todo) error {
		beforeRev = t.Revision
		old := *t
		oldTags := append([]string(nil), t.Tags...)
		if projectSet {
			t.ProjectID = projectID
		}
		if body.Title != nil {
			t.Title = *body.Title
		}
		if body.Body != nil {
			t.Body = *body.Body
		}
		if body.Status != nil {
			t.Status = strings.ToLower(strings.TrimSpace(*body.Status))
		}
		if body.Priority != nil {
			t.Priority = strings.ToLower(strings.TrimSpace(*body.Priority))
		}
		if body.Tags != nil {
			t.Tags = *body.Tags
		}
		if err := t.Validate(); err != nil {
			return err
		}
		changed = todoChanges(old, oldTags, *t)
		return nil
	})
	if errors.Is(err, store.ErrTodoStale) {
		detail, _ := s.todoDetailView(r.Context(), td)
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "todo": detail})
		return
	}
	if !s.todoErr(w, err) {
		return
	}
	if addedNote != nil {
		changed = append(changed, "note")
	}
	if (td.Revision != beforeRev || addedNote != nil) && len(changed) > 0 {
		action := "todo.update"
		if td.Revision == beforeRev && addedNote != nil {
			action = "todo.note"
		}
		s.audit(r.Context(), store.AuditEntry{
			LaneID: l.ID, Actor: "admin", Action: action,
			Detail: todoAuditDetail(td, changed), Result: "ok",
		})
	}
	detail, err := s.todoDetailView(r.Context(), td)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) apiDeleteTodo(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	td, err := s.store.GetTodo(r.Context(), l.ID, r.PathValue("todo"))
	if !s.todoErr(w, err) {
		return
	}
	if err := s.store.DeleteTodo(r.Context(), l.ID, td.ID); !s.todoErr(w, err) {
		return
	}
	s.audit(r.Context(), store.AuditEntry{
		LaneID: l.ID, Actor: "admin", Action: "todo.delete",
		Detail: todoAuditDetail(td, nil), Result: "ok",
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) apiTodoRevisions(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	td, err := s.store.GetTodo(r.Context(), l.ID, r.PathValue("todo"))
	if !s.todoErr(w, err) {
		return
	}
	revs, err := s.store.TodoRevisions(r.Context(), td.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	actors := make([]string, len(revs))
	for i, rev := range revs {
		actors[i] = rev.UpdatedBy
	}
	names := s.actorNamesMap(r.Context(), l.ID, actors)
	out := make([]TodoRevisionView, len(revs))
	for i, rev := range revs {
		rev.UpdatedAt = rev.UpdatedAt.UTC()
		out[i] = TodoRevisionView{TodoRevision: rev, UpdatedByName: resolveActorName(names, rev.UpdatedBy)}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiAddTodoNote(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	var body struct {
		Body   string `json:"body"`
		Status string `json:"status,omitempty"`
	}
	if !decode(w, r, &body) {
		return
	}
	var change func(*store.Todo) error
	var changed []string
	beforeRev := 0
	if st := strings.ToLower(strings.TrimSpace(body.Status)); st != "" {
		change = func(t *store.Todo) error {
			beforeRev = t.Revision
			if t.Status != st {
				changed = []string{fmt.Sprintf("status %s -> %s", t.Status, st)}
				t.Status = st
			}
			return nil
		}
	}
	td, note, err := s.store.UpdateTodo(r.Context(), l.ID, r.PathValue("todo"), 0, "admin", body.Body, change)
	if !s.todoErr(w, err) {
		return
	}
	if note == nil {
		writeError(w, http.StatusBadRequest, "note body is empty")
		return
	}
	changed = append(changed, "note")
	action := "todo.note"
	if td.Revision != beforeRev && change != nil {
		action = "todo.update"
	}
	s.audit(r.Context(), store.AuditEntry{
		LaneID: l.ID, Actor: "admin", Action: action,
		Detail: todoAuditDetail(td, changed), Result: "ok",
	})
	detail, err := s.todoDetailView(r.Context(), td)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	writeJSON(w, http.StatusCreated, detail)
}

func (s *Server) apiDeleteTodoNote(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	td, err := s.store.GetTodo(r.Context(), l.ID, r.PathValue("todo"))
	if !s.todoErr(w, err) {
		return
	}
	if err := s.store.DeleteTodoNote(r.Context(), td.ID, r.PathValue("note")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "note not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func todoChanges(old store.Todo, oldTags []string, next store.Todo) []string {
	var out []string
	if old.ProjectID != next.ProjectID {
		out = append(out, "project")
	}
	if old.Title != next.Title {
		out = append(out, "title")
	}
	if old.Status != next.Status {
		out = append(out, fmt.Sprintf("status %s -> %s", old.Status, next.Status))
	}
	if old.Priority != next.Priority {
		out = append(out, fmt.Sprintf("priority %s -> %s", old.Priority, next.Priority))
	}
	if !slices.Equal(oldTags, next.Tags) {
		out = append(out, "tags")
	}
	if old.Body != next.Body {
		out = append(out, "body")
	}
	return out
}

// --- Consumer API ---

func (s *Server) cListTodos(w http.ResponseWriter, r *http.Request) {
	c := consumerFrom(r)
	f, err := s.parseTodoFilter(r.Context(), c.laneID, r)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "project not found")
			return
		}
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	todos, total, err := s.store.ListTodos(r.Context(), f)
	if err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, s.todoViews(r.Context(), c.laneID, todos))
}

func (s *Server) cGetTodo(w http.ResponseWriter, r *http.Request) {
	c := consumerFrom(r)
	td, err := s.store.GetTodo(r.Context(), c.laneID, r.PathValue("todo"))
	if !s.todoErr(w, err) {
		return
	}
	detail, err := s.todoDetailView(r.Context(), td)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) cUpdateTodo(w http.ResponseWriter, r *http.Request) {
	c := consumerFrom(r)
	var in mcp.UpdateTodoInput
	if !decodeConsumer(w, r, &in) {
		return
	}
	hasTextEdit := in.OldText != "" || in.NewText != "" || len(in.Edits) > 0
	if in.Body != "" && hasTextEdit {
		writeError(w, http.StatusBadRequest, "use body, or old_text/new_text/edits, not both")
		return
	}
	if len(in.Edits) > 0 && (in.OldText != "" || in.NewText != "") {
		writeError(w, http.StatusBadRequest, "use old_text/new_text, or edits, not both")
		return
	}
	var projectID string
	projectSet := false
	if in.Project != nil {
		projectSet = true
		var err error
		projectID, err = s.resolveProjectRef(r.Context(), c.laneID, *in.Project)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusBadRequest, "project %q not found", *in.Project)
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "%v", err)
			return
		}
	}

	ref := strings.TrimSpace(in.ID)
	if ref == "" {
		if in.OldText != "" || len(in.Edits) > 0 {
			writeError(w, http.StatusBadRequest, "a new todo has no body to replace; pass body or new_text")
			return
		}
		td := store.Todo{
			ProjectID: projectID,
			Title:     in.Title,
			Body:      in.Body + in.NewText,
			Status:    strings.ToLower(strings.TrimSpace(in.Status)),
			Priority:  strings.ToLower(strings.TrimSpace(in.Priority)),
			Tags:      in.Tags,
		}
		created, _, err := s.store.CreateTodoWithNote(r.Context(), c.laneID, td, c.keyID, in.Note)
		s.cAudit(r.Context(), c, "todo.create", "", todoAuditDetail(created, nil), err)
		if !s.todoErr(w, err) {
			return
		}
		detail, err := s.todoDetailView(r.Context(), created)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "%v", err)
			return
		}
		writeJSON(w, http.StatusCreated, detail)
		return
	}

	var changed []string
	beforeRev := 0
	td, addedNote, err := s.store.UpdateTodo(r.Context(), c.laneID, ref, in.Revision, c.keyID, in.Note, func(t *store.Todo) error {
		beforeRev = t.Revision
		changed = changed[:0]
		if projectSet && t.ProjectID != projectID {
			t.ProjectID = projectID
			changed = append(changed, "project")
		}
		if title := strings.TrimSpace(in.Title); title != "" && title != t.Title {
			t.Title = title
			changed = append(changed, "title")
		}
		if st := strings.ToLower(strings.TrimSpace(in.Status)); st != "" && st != t.Status {
			changed = append(changed, fmt.Sprintf("status %s -> %s", t.Status, st))
			t.Status = st
		}
		if prio := strings.ToLower(strings.TrimSpace(in.Priority)); prio != "" && prio != t.Priority {
			changed = append(changed, fmt.Sprintf("priority %s -> %s", t.Priority, prio))
			t.Priority = prio
		}
		if in.Tags != nil {
			norm, err := store.NormalizeTags(in.Tags)
			if err != nil {
				return err
			}
			if !slices.Equal(norm, t.Tags) {
				t.Tags = norm
				changed = append(changed, "tags")
			}
		}
		switch {
		case in.Body != "":
			if in.Revision == 0 {
				return fmt.Errorf("replacing the whole body needs revision (now %d), or use old_text/new_text/edits", t.Revision)
			}
			if in.Body != t.Body {
				t.Body = in.Body
				changed = append(changed, "body replaced")
			}
		case len(in.Edits) > 0:
			nextBody, err := files.ApplyEdits(t.Body, in.Edits, "the body")
			if err != nil {
				return err
			}
			if nextBody != t.Body {
				t.Body = nextBody
				changed = append(changed, "body edited")
			}
		case in.OldText != "":
			n := strings.Count(t.Body, in.OldText)
			if n != 1 {
				return fmt.Errorf("old_text occurs %d times in the body; it must occur exactly once", n)
			}
			nextBody := strings.Replace(t.Body, in.OldText, in.NewText, 1)
			if nextBody != t.Body {
				t.Body = nextBody
				changed = append(changed, "body edited")
			}
		case in.NewText != "":
			if t.Body != "" && !strings.HasSuffix(t.Body, "\n") {
				t.Body += "\n"
			}
			t.Body += in.NewText
			changed = append(changed, "body appended")
		}
		return t.Validate()
	})
	if err != nil {
		s.cAudit(r.Context(), c, "todo.update", "", map[string]any{"title": cmp.Or(td.Title, ref), "number": td.Number}, err)
		if !s.todoErr(w, err) {
			return
		}
		return
	}
	if addedNote != nil {
		changed = append(changed, "note added")
	}
	if td.Revision != beforeRev || addedNote != nil {
		action := "todo.update"
		if td.Revision == beforeRev && addedNote != nil {
			action = "todo.note"
		}
		s.cAudit(r.Context(), c, action, "", todoAuditDetail(td, changed), nil)
	}
	detail, err := s.todoDetailView(r.Context(), td)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}
