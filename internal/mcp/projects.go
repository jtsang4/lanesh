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

// LocationView is a project location with what its machine reports about it
// now. Info is nil when the path could not be checked; Note says why.
type LocationView struct {
	MachineID   string             `json:"machine_id"`
	MachineName string             `json:"machine_name"`
	Path        string             `json:"path"`
	Online      bool               `json:"online"`
	Removed     bool               `json:"removed,omitempty"` // the machine left the lane
	Info        *protocol.PathInfo `json:"info,omitempty"`
	Note        string             `json:"note,omitempty"`
}

// Projects is the part of Backend that stores projects.
type Projects interface {
	ListProjects(ctx context.Context, laneID string) ([]store.Project, error)
	GetProject(ctx context.Context, laneID, ref string) (store.Project, error)
	CreateProject(ctx context.Context, laneID string, p store.Project, actor string) (store.Project, error)
	UpdateProject(ctx context.Context, laneID, ref string, base int, actor string, change func(*store.Project) error) (store.Project, error)
	// InspectLocations checks each location on its machine, in order.
	InspectLocations(ctx context.Context, laneID string, locs []store.Location) []LocationView
	// MachineNames names machines of the lane, including ones that left it.
	MachineNames(ctx context.Context, laneID string, ids []string) map[string]string
	// ActorNames maps access key IDs to their display names in one lookup.
	ActorNames(ctx context.Context, laneID string, actors []string) map[string]string
}

func resolveActor(names map[string]string, actor string) string {
	if actor == "" || actor == "admin" {
		return "admin"
	}
	if n := names[actor]; n != "" {
		return n
	}
	return actor
}

func (t *Tools) actorNames(ctx context.Context, laneID string, actors []string) map[string]string {
	var need []string
	for _, a := range actors {
		if a != "" && a != "admin" {
			need = append(need, a)
		}
	}
	if len(need) == 0 {
		return nil
	}
	return t.backend.ActorNames(ctx, laneID, need)
}

func (t *Tools) actorName(ctx context.Context, laneID, actor string) string {
	return resolveActor(t.actorNames(ctx, laneID, []string{actor}), actor)
}

// --- get_project ---

// GetProjectInput selects a project.
type GetProjectInput struct {
	Project string `json:"project,omitempty" jsonschema:"name; omit to list"`
	Offset  int    `json:"offset,omitempty" jsonschema:"context byte offset"`
}

func (t *Tools) getProject(ctx context.Context, c caller, in GetProjectInput) (*text, error) {
	if strings.TrimSpace(in.Project) == "" {
		return t.listProjects(ctx, c)
	}
	p, err := t.backend.GetProject(ctx, c.laneID, in.Project)
	if errors.Is(err, store.ErrNotFound) {
		return nil, t.unknownProject(ctx, c, in.Project)
	}
	if err != nil {
		return nil, err
	}
	var (
		todos []store.Todo
		total int
	)
	actors := []string{p.UpdatedBy}
	if in.Offset <= 0 {
		const projectTodoPreview = 10
		if list, n, err := t.backend.ListTodos(ctx, store.TodoFilter{
			LaneID:    c.laneID,
			ProjectID: p.ID,
			Status:    store.TodoFilterActive,
			Limit:     projectTodoPreview,
		}); err == nil && n > 0 {
			todos, total = list, n
			for _, td := range todos {
				if td.Status == store.TodoInProgress && td.ClaimedBy != "" {
					actors = append(actors, td.ClaimedBy)
				}
			}
		}
	}
	names := t.actorNames(ctx, c.laneID, actors)

	var out text
	out.line("[lanesh] project %q (revision %d, updated %s by %s)", p.Name, p.Revision,
		p.UpdatedAt.UTC().Format("2006-01-02 15:04 UTC"), resolveActor(names, p.UpdatedBy))

	// Pre-render the active todos preview on the first page so the context slice
	// budget accounts for it and default get_project stays under ~10 KB inline.
	var todoSection text
	if in.Offset <= 0 {
		writeLocations(&out, t.backend.InspectLocations(ctx, c.laneID, p.Locations))
		if total > 0 {
			todoSection.line("Active todos (%d):", total)
			for _, td := range todos {
				todoSection.raw(formatTodoLine(td, names, false))
			}
			if total > len(todos) {
				todoSection.line("… and %d more (call get_todo(project=%q)).", total-len(todos), p.Name)
			}
			todoSection.line("Read a todo with get_todo(id=%q) or add one with update_todo(project=%q, title=...).", fmt.Sprint(todos[0].Number), p.Name)
		} else {
			todoSection.line("Active todos: none (add one with update_todo(project=%q, title=...)).", p.Name)
		}
	}
	if strings.TrimSpace(p.Context) == "" {
		out.line("Context: empty. Add what an agent should know with update_project.")
	} else {
		budget := max(projectInlineBytes-out.b.Len()-todoSection.b.Len()-160, 1024)
		chunk, start, end := sliceText(p.Context, in.Offset, budget)
		span := ""
		if start > 0 || end < len(p.Context) {
			span = fmt.Sprintf(" (bytes %d-%d of %d)", start, end, len(p.Context))
		}
		out.line("[lanesh] begin context%s", span)
		if chunk != "" {
			out.raw(chunk)
		}
		out.line("[lanesh] end context")
		if end < len(p.Context) {
			out.line("[lanesh] context continues: %d more bytes; read on with get_project(project=%q, offset=%d)", len(p.Context)-end, p.Name, end)
		}
	}
	if todoSection.b.Len() > 0 {
		out.b.WriteString(todoSection.b.String())
	}
	out.line("Change project with update_project (old_text/new_text, edits, or context with revision %d).", p.Revision)
	return &out, nil
}

func (t *Tools) listProjects(ctx context.Context, c caller) (*text, error) {
	ps, err := t.backend.ListProjects(ctx, c.laneID)
	if err != nil {
		return nil, err
	}
	var out text
	if len(ps) == 0 {
		out.line("[lanesh] this lane has no projects yet. Create one with update_project and create: true.")
		return &out, nil
	}
	counts, _, _ := t.backend.ActiveTodoCounts(ctx, c.laneID)
	out.line("[lanesh] %s in this lane:", plural(len(ps), "project", "projects"))
	shown := 0
	for _, p := range ps {
		line := "- " + p.Name
		if n := counts[p.ID].Active; n > 0 {
			line += " (" + plural(n, "todo", "todos") + ")"
		}
		if s := p.Summary(); s != "" {
			line += ": " + shorten(s, descMaxRunes)
		}
		if out.tokens()+estimateTokens(line) > resultBudget {
			break
		}
		out.raw(line)
		shown++
	}
	if rest := len(ps) - shown; rest > 0 {
		names := make([]string, 0, rest)
		for _, p := range ps[shown:] {
			names = append(names, p.Name)
		}
		out.line("[lanesh] %d more, names only: %s", rest, strings.Join(names, ", "))
	}
	out.line("Read one with get_project and its name.")
	return &out, nil
}

func (t *Tools) unknownProject(ctx context.Context, c caller, ref string) error {
	ps, _ := t.backend.ListProjects(ctx, c.laneID)
	names := make([]string, len(ps))
	for i, p := range ps {
		names[i] = p.Name
	}
	if len(names) == 0 {
		return fmt.Errorf("no project %q; this lane has no projects (create one with update_project and create: true)", ref)
	}
	return fmt.Errorf("no project %q (projects: %s)", ref, strings.Join(names, ", "))
}

// writeLocations lists a project's locations with what their machines report.
func writeLocations(out *text, locs []LocationView) {
	if len(locs) == 0 {
		out.line("Locations: none")
		return
	}
	out.line("Locations (where this project lives; a guide, not a limit):")
	for _, l := range locs {
		realNote := ""
		if l.Info != nil && l.Info.RealPath != "" && l.Info.RealPath != l.Info.Resolved {
			realNote = fmt.Sprintf(" (real path: %s)", l.Info.RealPath)
		}
		out.line("- %s %s%s: %s", l.MachineName, l.Path, realNote, locationState(l))
	}
}

func locationState(l LocationView) string {
	switch {
	case l.Removed:
		return "the machine left the lane"
	case l.Info == nil:
		return l.Note
	case l.Info.Error != "":
		return l.Info.Error
	case !l.Info.Exists:
		return "does not exist"
	case !l.Info.Dir:
		return "a file, not a directory"
	}
	var parts []string
	if l.Info.Git {
		g := "git"
		if l.Info.Worktree {
			g = "git worktree"
		}
		if l.Info.Branch != "" {
			g += ", branch " + l.Info.Branch
		}
		if l.Info.Commit != "" && !strings.HasPrefix(l.Info.Branch, "detached at ") {
			g += " (" + l.Info.Commit + ")"
		}
		parts = append(parts, g)
	}
	if len(l.Info.AgentFiles) > 0 {
		files := make([]string, len(l.Info.AgentFiles))
		for i, f := range l.Info.AgentFiles {
			if name, target, ok := strings.Cut(f, " -> "); ok {
				f = name + " (same file as " + target + ")"
			}
			files[i] = f
		}
		read := "read it before working there"
		if len(files) > 1 {
			read = "read them before working there"
		}
		parts = append(parts, "has "+strings.Join(files, ", ")+": "+read)
	}
	if len(parts) == 0 {
		return "exists"
	}
	return strings.Join(parts, "; ")
}

// --- update_project ---

// LocationInput names a machine and a path on it.
type LocationInput struct {
	Machine string `json:"machine"`
	Path    string `json:"path"`
}

// UpdateProjectInput creates or changes a project.
type UpdateProjectInput struct {
	Project         string                `json:"project"`
	Create          bool                  `json:"create,omitempty" jsonschema:"create new"`
	Rename          string                `json:"rename,omitempty"`
	OldText         string                `json:"old_text,omitempty" jsonschema:"unique text to replace"`
	NewText         string                `json:"new_text,omitempty" jsonschema:"replacement (or append)"`
	Edits           []protocol.FileEditOp `json:"edits,omitempty" jsonschema:"atomic [{old_text, new_text}]"`
	Context         string                `json:"context,omitempty" jsonschema:"full Markdown (needs revision)"`
	Revision        int                   `json:"revision,omitempty" jsonschema:"expected revision"`
	AddLocations    []LocationInput       `json:"add_locations,omitempty"`
	RemoveLocations []LocationInput       `json:"remove_locations,omitempty"`
}

func (t *Tools) updateProject(ctx context.Context, c caller, in UpdateProjectInput) (*text, error) {
	if strings.TrimSpace(in.Project) == "" {
		return nil, errors.New("project is required")
	}
	hasTextEdit := in.OldText != "" || in.NewText != "" || len(in.Edits) > 0
	if in.Context != "" && hasTextEdit {
		return nil, errors.New("use context, or old_text/new_text/edits, not both")
	}
	if len(in.Edits) > 0 && (in.OldText != "" || in.NewText != "") {
		return nil, errors.New("use old_text/new_text, or edits, not both")
	}
	add, err := t.resolveLocations(ctx, c, in.AddLocations)
	if err != nil {
		return nil, err
	}
	actor := c.keyID
	var out text

	if in.Create {
		if in.OldText != "" || len(in.Edits) > 0 {
			return nil, errors.New("a new project has no text to replace; give its context")
		}
		p := store.Project{Name: in.Project, Context: in.Context + in.NewText, Locations: add}
		if in.Rename != "" {
			p.Name = in.Rename
		}
		created, err := t.backend.CreateProject(ctx, c.laneID, p, actor)
		t.auditProject(ctx, c, "project.create", cmp.Or(created.Name, strings.TrimSpace(p.Name)), created.Revision, nil, err)
		if errors.Is(err, store.ErrConflict) {
			return nil, fmt.Errorf("project %q already exists; read it with get_project and update it without create", in.Project)
		}
		if err != nil {
			return nil, err
		}
		out.line("[lanesh] created project %q (revision 1).", created.Name)
		return &out, nil
	}

	// Names of the machines the project's locations name, for removals; looked
	// up first, since the update's callback must not use the store.
	var names map[string]string
	if len(in.RemoveLocations) > 0 {
		cur, err := t.backend.GetProject(ctx, c.laneID, in.Project)
		if errors.Is(err, store.ErrNotFound) {
			return nil, t.unknownProject(ctx, c, in.Project)
		}
		if err != nil {
			return nil, err
		}
		ids := make([]string, len(cur.Locations))
		for i, l := range cur.Locations {
			ids[i] = l.MachineID
		}
		names = t.backend.MachineNames(ctx, c.laneID, ids)
	}
	var changed []string
	var beforeCtx, afterCtx string
	before := 0
	p, err := t.backend.UpdateProject(ctx, c.laneID, in.Project, in.Revision, actor, func(p *store.Project) error {
		before = p.Revision
		beforeCtx = p.Context
		changed = changed[:0]
		if in.Rename != "" && strings.TrimSpace(in.Rename) != p.Name {
			p.Name = in.Rename
			changed = append(changed, "renamed")
		}
		switch {
		case in.Context != "":
			if in.Revision <= 0 {
				return fmt.Errorf("replacing the whole context needs the revision you read (now %d), or use old_text/new_text/edits", p.Revision)
			}
			p.Context = in.Context
			changed = append(changed, "context replaced")
		case len(in.Edits) > 0:
			nextCtx, err := files.ApplyEdits(p.Context, in.Edits, "the context")
			if err != nil {
				return fmt.Errorf("%w (read it again with get_project)", err)
			}
			if nextCtx != p.Context {
				p.Context = nextCtx
				changed = append(changed, "context edited")
			}
		case in.OldText != "":
			n := strings.Count(p.Context, in.OldText)
			if n != 1 {
				return fmt.Errorf("old_text occurs %d times in the context; it must occur exactly once (read it again with get_project)", n)
			}
			p.Context = strings.Replace(p.Context, in.OldText, in.NewText, 1)
			changed = append(changed, "context edited")
		case in.NewText != "":
			if p.Context != "" && !strings.HasSuffix(p.Context, "\n") {
				p.Context += "\n"
			}
			p.Context += in.NewText
			changed = append(changed, "context appended")
		}
		removed, err := removeLocations(p, in.RemoveLocations, names)
		if err != nil {
			return err
		}
		if removed > 0 {
			changed = append(changed, plural(removed, "location removed", "locations removed"))
		}
		added := 0
		for _, a := range add {
			if indexLocation(p.Locations, a) < 0 {
				p.Locations = append(p.Locations, a)
				added++
			}
		}
		if added > 0 {
			changed = append(changed, plural(added, "location added", "locations added"))
		}
		afterCtx = p.Context
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, t.unknownProject(ctx, c, in.Project)
	}
	if err != nil {
		t.auditProject(ctx, c, "project.update", p.Name, p.Revision, changed, err)
	}
	if errors.Is(err, store.ErrStale) {
		return nil, fmt.Errorf("%w; read it again with get_project and redo your change", err)
	}
	if err != nil {
		return nil, err
	}
	if p.Revision == before {
		out.line("[lanesh] project %q unchanged (revision %d).", p.Name, p.Revision)
		return &out, nil
	}
	t.auditProject(ctx, c, "project.update", p.Name, p.Revision, changed, nil)
	out.line("[lanesh] project %q saved as revision %d: %s.", p.Name, p.Revision, strings.Join(changed, ", "))
	if beforeCtx != afterCtx {
		if diff := files.UnifiedDiff(beforeCtx, afterCtx, 2, editDiffBytes); diff != "" {
			out.line("[lanesh] begin diff")
			out.raw(diff)
			out.line("[lanesh] end diff")
		}
	}
	return &out, nil
}

// removeLocations removes the given locations from p. A machine is matched
// by ID or by name (names maps machine IDs to names, including machines that
// have left the lane, so that their locations can be removed).
func removeLocations(p *store.Project, in []LocationInput, names map[string]string) (int, error) {
	removed := 0
	for _, r := range in {
		path := strings.TrimSpace(r.Path)
		i := slices.IndexFunc(p.Locations, func(l store.Location) bool {
			return l.Path == path && (l.MachineID == r.Machine || strings.EqualFold(names[l.MachineID], r.Machine))
		})
		if i < 0 {
			return removed, fmt.Errorf("the project has no location %s %s", r.Machine, path)
		}
		p.Locations = slices.Delete(p.Locations, i, i+1)
		removed++
	}
	return removed, nil
}

func indexLocation(locs []store.Location, l store.Location) int {
	for i, x := range locs {
		if x.MachineID == l.MachineID && x.Path == l.Path {
			return i
		}
	}
	return -1
}

// resolveLocations turns machine names into IDs. Machines must be in the lane;
// paths are taken as given.
func (t *Tools) resolveLocations(ctx context.Context, c caller, in []LocationInput) ([]store.Location, error) {
	out := make([]store.Location, 0, len(in))
	for _, l := range in {
		m, err := t.backend.Resolve(ctx, c.laneID, l.Machine)
		if err != nil {
			return nil, err
		}
		out = append(out, store.Location{MachineID: m.ID, Path: strings.TrimSpace(l.Path)})
	}
	return out, nil
}

func (t *Tools) auditProject(ctx context.Context, c caller, action, name string, revision int, changed []string, err error) {
	detail := map[string]any{"name": name, "revision": revision}
	if len(changed) > 0 {
		detail["changes"] = strings.Join(changed, ", ")
	}
	t.audit(ctx, c, action, Machine{}, detail, err)
}
