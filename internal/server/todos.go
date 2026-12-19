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

func (b backend) ApplyTodoUpdate(ctx context.Context, laneID, actor string, in mcp.UpdateTodoInput) (mcp.TodoUpdateResult, error) {
	return b.s.applyTodoUpdate(ctx, laneID, actor, in)
}

func (b backend) ListTodoNotes(ctx context.Context, todoID string) ([]store.TodoNote, error) {
	return b.s.store.ListTodoNotes(ctx, todoID)
}

func (b backend) ActiveTodoCounts(ctx context.Context, laneID string) (map[string]store.TodoCounts, store.TodoCounts, error) {
	return b.s.store.ActiveTodoCounts(ctx, laneID)
}

func (s *Server) applyTodoUpdate(ctx context.Context, laneID, actor string, in mcp.UpdateTodoInput) (mcp.TodoUpdateResult, error) {
	patch := files.TextPatch{Full: in.Body, OldText: in.OldText, NewText: in.NewText, Edits: in.Edits}
	if err := patch.Validate("body"); err != nil {
		return mcp.TodoUpdateResult{}, err
	}

	// Resolve target project up front (UpdateTodo callbacks must not query the store).
	var projectID string
	projectSet := false
	if in.Project != nil {
		projectSet = true
		var err error
		projectID, err = s.resolveProjectRef(ctx, laneID, *in.Project)
		if errors.Is(err, store.ErrNotFound) {
			return mcp.TodoUpdateResult{}, &mcp.ProjectNotFoundError{Ref: strings.TrimSpace(*in.Project)}
		}
		if err != nil {
			return mcp.TodoUpdateResult{}, err
		}
	}

	ref := strings.TrimSpace(in.ID)
	if ref == "" {
		if patch.HasReplacement() {
			return mcp.TodoUpdateResult{}, errors.New("a new todo has no body to replace; pass body or new_text")
		}
		td := store.Todo{
			ProjectID: projectID,
			Title:     in.Title,
			Body:      patch.InitialText(),
			Status:    strings.TrimSpace(strings.ToLower(in.Status)),
			Priority:  strings.TrimSpace(strings.ToLower(in.Priority)),
			Tags:      in.Tags,
		}
		created, addedNote, err := s.store.CreateTodoWithNote(ctx, laneID, td, actor, in.Note)
		s.auditResult(ctx, laneID, actor, "todo.create", todoAuditDetail(created, nil), err)
		if err != nil {
			return mcp.TodoUpdateResult{}, err
		}
		return mcp.TodoUpdateResult{Todo: created, AddedNote: addedNote != nil}, nil
	}

	var before store.Todo
	var changed []string
	td, addedNote, err := s.store.UpdateTodo(ctx, laneID, ref, in.Revision, actor, in.Note, func(t *store.Todo) error {
		before = *t
		before.Tags = append([]string(nil), t.Tags...)
		changed = changed[:0]
		if projectSet && t.ProjectID != projectID {
			t.ProjectID = projectID
			changed = append(changed, "project")
		}
		if title := strings.TrimSpace(in.Title); title != "" && title != t.Title {
			t.Title = title
			changed = append(changed, "title")
		}
		if st := strings.TrimSpace(strings.ToLower(in.Status)); st != "" && st != t.Status {
			changed = append(changed, fmt.Sprintf("status %s -> %s", t.Status, st))
			t.Status = st
		}
		if prio := strings.TrimSpace(strings.ToLower(in.Priority)); prio != "" && prio != t.Priority {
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
		if patch.Mode() == files.TextPatchReplace && in.Revision <= 0 {
			return fmt.Errorf("replacing the whole body needs the revision you read (now %d), or use old_text/new_text/edits", t.Revision)
		}
		nextBody, mode, err := patch.Apply(t.Body, "the body")
		if err != nil {
			return &files.TextPatchError{Err: err}
		}
		if nextBody != t.Body {
			t.Body = nextBody
			changed = append(changed, "body "+string(mode))
		}
		return nil
	})
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			detail := todoAuditDetail(td, changed)
			if td.Title == "" {
				detail["title"] = cmp.Or(td.Title, ref)
			}
			s.auditResult(ctx, laneID, actor, "todo.update", detail, err)
		}
		return mcp.TodoUpdateResult{}, err
	}

	if addedNote != nil {
		changed = append(changed, "note added")
	}
	if td.Revision != before.Revision || addedNote != nil {
		action := "todo.update"
		if td.Revision == before.Revision && addedNote != nil {
			action = "todo.note"
		}
		s.auditResult(ctx, laneID, actor, action, todoAuditDetail(td, changed), nil)
	}
	return mcp.TodoUpdateResult{Before: &before, Todo: td, Changes: changed, AddedNote: addedNote != nil}, nil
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

func buildTodoView(td store.Todo, names map[string]string) TodoView {
	td = normalizeTodoTimes(td)
	v := TodoView{
		Todo:          td,
		CreatedByName: resolveActorName(names, td.CreatedBy),
		UpdatedByName: resolveActorName(names, td.UpdatedBy),
	}
	if td.ClaimedBy != "" {
		v.ClaimedByName = resolveActorName(names, td.ClaimedBy)
	}
	return v
}

func (s *Server) todoViews(ctx context.Context, laneID string, list []store.Todo) []TodoView {
	actors := make([]string, 0, len(list)*3)
	for _, td := range list {
		actors = append(actors, td.CreatedBy, td.UpdatedBy, td.ClaimedBy)
	}
	names := s.actorNamesMap(ctx, laneID, actors)
	out := make([]TodoView, len(list))
	for i, td := range list {
		out[i] = buildTodoView(td, names)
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
	v := buildTodoView(td, names)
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

func (s *Server) serveListTodos(w http.ResponseWriter, r *http.Request, laneID string) {
	f, err := s.parseTodoFilter(r.Context(), laneID, r)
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
	w.Header().Set(HeaderTotalCount, strconv.Itoa(total))
	writeJSON(w, http.StatusOK, s.todoViews(r.Context(), laneID, todos))
}

func (s *Server) serveGetTodo(w http.ResponseWriter, r *http.Request, laneID string) {
	td, err := s.store.GetTodo(r.Context(), laneID, r.PathValue("todo"))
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

func (s *Server) apiListTodos(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	s.serveListTodos(w, r, l.ID)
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
	s.serveGetTodo(w, r, l.ID)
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

	var before store.Todo
	td, addedNote, err := s.store.UpdateTodo(r.Context(), l.ID, r.PathValue("todo"), body.BaseRevision, "admin", body.Note, func(t *store.Todo) error {
		before = *t
		before.Tags = append([]string(nil), t.Tags...)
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
	changed := todoChanges(before, before.Tags, td)
	if addedNote != nil {
		changed = append(changed, "note")
	}
	if (td.Revision != before.Revision || addedNote != nil) && len(changed) > 0 {
		action := "todo.update"
		if td.Revision == before.Revision && addedNote != nil {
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
	if strings.TrimSpace(body.Body) == "" {
		writeError(w, http.StatusBadRequest, "note body is empty")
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
	s.serveListTodos(w, r, consumerFrom(r).laneID)
}

func (s *Server) cGetTodo(w http.ResponseWriter, r *http.Request) {
	s.serveGetTodo(w, r, consumerFrom(r).laneID)
}

func (s *Server) cUpdateTodo(w http.ResponseWriter, r *http.Request) {
	c := consumerFrom(r)
	var in mcp.UpdateTodoInput
	if !decodeConsumer(w, r, &in) {
		return
	}
	res, err := s.applyTodoUpdate(r.Context(), c.laneID, c.keyID, in)
	if err != nil {
		var pnf *mcp.ProjectNotFoundError
		if errors.As(err, &pnf) {
			writeError(w, http.StatusBadRequest, "%v", pnf)
			return
		}
		s.todoErr(w, err)
		return
	}
	detail, err := s.todoDetailView(r.Context(), res.Todo)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	status := http.StatusOK
	if res.Before == nil {
		status = http.StatusCreated
	}
	writeJSON(w, status, detail)
}
