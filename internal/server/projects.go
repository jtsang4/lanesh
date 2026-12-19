package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jtsang4/lanesh/internal/files"
	"github.com/jtsang4/lanesh/internal/mcp"
	"github.com/jtsang4/lanesh/internal/protocol"
	"github.com/jtsang4/lanesh/internal/store"
)

// inspectTimeout bounds how long a project view waits for its machines.
const (
	inspectTimeout  = 3 * time.Second
	inspectCacheTTL = 10 * time.Second
)

type inspectCacheKey struct {
	laneID    string
	machineID string
	path      string
}

type inspectCacheEntry struct {
	info    protocol.PathInfo
	expires time.Time
}

// inspectCache memoizes successful path.inspect results briefly so repeated
// get_project calls and UI polls do not hammer remote daemons.
type inspectCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[inspectCacheKey]inspectCacheEntry
}

func newInspectCache(ttl time.Duration) *inspectCache {
	return &inspectCache{ttl: ttl, entries: map[inspectCacheKey]inspectCacheEntry{}}
}

func (c *inspectCache) get(laneID, machineID, path string) (protocol.PathInfo, bool) {
	if c == nil || c.ttl <= 0 {
		return protocol.PathInfo{}, false
	}
	k := inspectCacheKey{laneID: laneID, machineID: machineID, path: path}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[k]
	if !ok {
		return protocol.PathInfo{}, false
	}
	if time.Now().After(e.expires) {
		delete(c.entries, k)
		return protocol.PathInfo{}, false
	}
	return e.info, true
}

func (c *inspectCache) put(laneID, machineID, path string, info protocol.PathInfo) {
	if c == nil || c.ttl <= 0 || info.Error != "" {
		return
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= 1024 {
		for k, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, k)
			}
		}
	}
	c.entries[inspectCacheKey{laneID: laneID, machineID: machineID, path: path}] = inspectCacheEntry{
		info: info, expires: now.Add(c.ttl),
	}
}

func (c *inspectCache) dropMachine(laneID, machineID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if k.laneID == laneID && k.machineID == machineID {
			delete(c.entries, k)
		}
	}
}

// inspectLocations asks each machine about its project locations, all
// machines at once, and reports the result per location in order.
func (s *Server) inspectLocations(ctx context.Context, laneID string, locs []store.Location) []mcp.LocationView {
	out := make([]mcp.LocationView, len(locs))
	views, err := s.machineViews(ctx, laneID)
	if err != nil {
		for i, l := range locs {
			out[i] = mcp.LocationView{MachineID: l.MachineID, MachineName: l.MachineID, Path: l.Path, Note: "not checked: " + err.Error()}
		}
		return out
	}
	byID := make(map[string]MachineView, len(views))
	for _, v := range views {
		byID[v.ID] = v
	}
	var removedIDs []string
	byMachine := map[string][]int{}
	for i, l := range locs {
		out[i] = mcp.LocationView{MachineID: l.MachineID, MachineName: l.MachineID, Path: l.Path}
		v, ok := byID[l.MachineID]
		switch {
		case !ok:
			out[i].Removed = true
			removedIDs = append(removedIDs, l.MachineID)
		case !v.Online:
			out[i].MachineName, out[i].Note = v.Name, "machine offline; not checked"
		case !v.Policy.AllowExec:
			out[i].MachineName, out[i].Online = v.Name, true
			out[i].Note = "the machine does not allow file access; not checked"
		default:
			out[i].MachineName, out[i].Online = v.Name, true
			if cached, ok := s.inspect.get(laneID, l.MachineID, l.Path); ok {
				info := cached
				out[i].Info = &info
			} else {
				byMachine[l.MachineID] = append(byMachine[l.MachineID], i)
			}
		}
	}
	if len(removedIDs) > 0 {
		names, _ := s.store.MachineNames(ctx, laneID, removedIDs)
		for i := range out {
			if out[i].Removed && names[out[i].MachineID] != "" {
				out[i].MachineName = names[out[i].MachineID]
			}
		}
	}
	if len(byMachine) == 0 {
		return out
	}

	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for id, idx := range byMachine {
		wg.Go(func() {
			paths := make([]string, len(idx))
			for j, i := range idx {
				paths[j] = locs[i].Path
			}
			var res protocol.PathInspectResult
			err := s.call(ctx, laneID, id, protocol.MethodPathInspect, protocol.PathInspectParams{Paths: paths}, &res)
			for j, i := range idx {
				switch {
				case err == nil && j < len(res.Paths):
					info := res.Paths[j]
					out[i].Info = &info
					s.inspect.put(laneID, id, locs[i].Path, info)
				case err != nil && isUnsupported(err):
					out[i].Note = "the machine runs an older Lanesh and updates itself shortly; not checked"
				case err != nil && isTimeout(err):
					out[i].Note = "timed out (machine may be asleep, busy, or waiting on an OS privacy prompt)"
				case err != nil:
					out[i].Note = "not checked: " + err.Error()
				}
			}
		})
	}
	wg.Wait()
	return out
}

func isUnsupported(err error) bool {
	var pe *protocol.Error
	return errors.As(err, &pe) && pe.Code == protocol.CodeUnsupported
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pe *protocol.Error
	return errors.As(err, &pe) && pe.Code == protocol.CodeTimeout
}

// --- MCP backend ---

func (b backend) ListProjects(ctx context.Context, laneID string) ([]store.Project, error) {
	return b.s.store.ListProjects(ctx, laneID)
}

func (b backend) GetProject(ctx context.Context, laneID, ref string) (store.Project, error) {
	return b.s.store.GetProject(ctx, laneID, ref)
}

func (b backend) ApplyProjectUpdate(ctx context.Context, laneID, actor string, in mcp.UpdateProjectInput) (mcp.ProjectUpdateResult, error) {
	return b.s.applyProjectUpdate(ctx, laneID, actor, in)
}

func (b backend) InspectLocations(ctx context.Context, laneID string, locs []store.Location) []mcp.LocationView {
	return b.s.inspectLocations(ctx, laneID, locs)
}

func (b backend) ActorNames(ctx context.Context, laneID string, actors []string) map[string]string {
	return b.s.actorNamesMap(ctx, laneID, actors)
}

func pluralCount(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func (s *Server) auditResult(ctx context.Context, laneID, actor, action string, detail map[string]any, err error) {
	result := "ok"
	if err != nil {
		result = "error: " + truncate(err.Error(), 300)
	}
	s.audit(ctx, store.AuditEntry{
		LaneID: laneID, Actor: actor, Action: action, Detail: detail, Result: result,
	})
}

func (s *Server) applyProjectUpdate(ctx context.Context, laneID, actor string, in mcp.UpdateProjectInput) (mcp.ProjectUpdateResult, error) {
	if strings.TrimSpace(in.Project) == "" {
		return mcp.ProjectUpdateResult{}, errors.New("project is required")
	}
	patch := files.TextPatch{Full: in.Context, OldText: in.OldText, NewText: in.NewText, Edits: in.Edits}
	if err := patch.Validate("context"); err != nil {
		return mcp.ProjectUpdateResult{}, err
	}
	add := make([]store.Location, 0, len(in.AddLocations))
	for _, l := range in.AddLocations {
		m, err := s.resolveMachine(ctx, laneID, l.Machine)
		if err != nil {
			return mcp.ProjectUpdateResult{}, err
		}
		path := strings.TrimSpace(l.Path)
		if path == "" {
			return mcp.ProjectUpdateResult{}, errors.New("location path is required")
		}
		add = append(add, store.Location{MachineID: m.ID, Path: path})
	}

	if in.Create {
		if patch.HasReplacement() {
			return mcp.ProjectUpdateResult{}, errors.New("a new project has no text to replace; give its context")
		}
		p := store.Project{
			Name:      cmp.Or(in.Rename, in.Project),
			Context:   patch.InitialText(),
			Locations: add,
		}
		created, err := s.store.CreateProject(ctx, laneID, p, actor)
		s.auditResult(ctx, laneID, actor, "project.create", map[string]any{
			"name":     cmp.Or(created.Name, strings.TrimSpace(p.Name)),
			"revision": created.Revision,
		}, err)
		if err != nil {
			return mcp.ProjectUpdateResult{}, err
		}
		return mcp.ProjectUpdateResult{Project: created}, nil
	}

	// Names of the machines the project's locations name, for removals; looked
	// up before UpdateProject, whose callback holds the store's only connection.
	var names map[string]string
	if len(in.RemoveLocations) > 0 {
		cur, err := s.store.GetProject(ctx, laneID, in.Project)
		if err != nil {
			return mcp.ProjectUpdateResult{}, err
		}
		ids := make([]string, len(cur.Locations))
		for i, l := range cur.Locations {
			ids[i] = l.MachineID
		}
		names, _ = s.store.MachineNames(ctx, laneID, ids)
	}

	var before store.Project
	var changed []string
	p, err := s.store.UpdateProject(ctx, laneID, in.Project, in.Revision, actor, func(p *store.Project) error {
		before = *p
		before.Locations = append([]store.Location(nil), p.Locations...)
		changed = changed[:0]
		if in.Rename != "" && strings.TrimSpace(in.Rename) != p.Name {
			p.Name = in.Rename
			changed = append(changed, "renamed")
		}
		if patch.Mode() == files.TextPatchReplace && in.Revision <= 0 {
			return fmt.Errorf("replacing the whole context needs the revision you read (now %d), or use old_text/new_text/edits", p.Revision)
		}
		nextCtx, mode, err := patch.Apply(p.Context, "the context")
		if err != nil {
			return &files.TextPatchError{Err: err}
		}
		if nextCtx != p.Context {
			p.Context = nextCtx
			changed = append(changed, "context "+string(mode))
		}
		removed := 0
		for _, rem := range in.RemoveLocations {
			path := strings.TrimSpace(rem.Path)
			idx := slices.IndexFunc(p.Locations, func(l store.Location) bool {
				return l.Path == path && (l.MachineID == rem.Machine || strings.EqualFold(names[l.MachineID], rem.Machine))
			})
			if idx < 0 {
				return fmt.Errorf("the project has no location %s %s", rem.Machine, path)
			}
			p.Locations = slices.Delete(p.Locations, idx, idx+1)
			removed++
		}
		if removed > 0 {
			changed = append(changed, pluralCount(removed, "location removed", "locations removed"))
		}
		added := 0
		for _, a := range add {
			if !slices.Contains(p.Locations, a) {
				p.Locations = append(p.Locations, a)
				added++
			}
		}
		if added > 0 {
			changed = append(changed, pluralCount(added, "location added", "locations added"))
		}
		return nil
	})
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			detail := map[string]any{"name": cmp.Or(p.Name, in.Project), "revision": p.Revision}
			if len(changed) > 0 {
				detail["changes"] = strings.Join(changed, ", ")
			}
			s.auditResult(ctx, laneID, actor, "project.update", detail, err)
		}
		return mcp.ProjectUpdateResult{}, err
	}
	if p.Revision != before.Revision {
		detail := map[string]any{"name": p.Name, "revision": p.Revision}
		if len(changed) > 0 {
			detail["changes"] = strings.Join(changed, ", ")
		}
		s.auditResult(ctx, laneID, actor, "project.update", detail, nil)
	}
	return mcp.ProjectUpdateResult{Before: &before, Project: p, Changes: changed}, nil
}

// --- admin API ---

// ProjectSummary is a project in the list of a lane's projects.
type ProjectSummary struct {
	ID         string             `json:"id"`
	Name       string             `json:"name"`
	Summary    string             `json:"summary"`
	Locations  []mcp.LocationView `json:"locations"`
	TodoCounts store.TodoCounts   `json:"todo_counts"`
	Revision   int                `json:"revision"`
	UpdatedAt  time.Time          `json:"updated_at"`
	UpdatedBy  string             `json:"updated_by"`
}

// ProjectView is a project with its locations as their machines report them.
type ProjectView struct {
	store.Project
	Locations     []mcp.LocationView `json:"locations"`
	TodoCounts    store.TodoCounts   `json:"todo_counts"`
	UpdatedByName string             `json:"updated_by_name"`
}

// projectBody is the body of project create and update requests. Fields left
// out of an update keep their value.
type projectBody struct {
	Name      *string           `json:"name"`
	Context   *string           `json:"context"`
	Locations *[]store.Location `json:"locations"`
	// BaseRevision makes an update fail with 409 if the project changed since.
	BaseRevision int `json:"base_revision"`
}

func (s *Server) projectSummaries(ctx context.Context, laneID string) ([]ProjectSummary, error) {
	ps, err := s.store.ListProjects(ctx, laneID)
	if err != nil {
		return nil, err
	}
	views, _ := s.machineViews(ctx, laneID)
	byID := make(map[string]MachineView, len(views))
	for _, v := range views {
		byID[v.ID] = v
	}
	var removed []string
	actors := make([]string, len(ps))
	for i, p := range ps {
		actors[i] = p.UpdatedBy
		for _, loc := range p.Locations {
			if _, ok := byID[loc.MachineID]; !ok {
				removed = append(removed, loc.MachineID)
			}
		}
	}
	removedNames, _ := s.store.MachineNames(ctx, laneID, unique(removed))
	actorNames := s.actorNamesMap(ctx, laneID, actors)
	todoCounts, _, _ := s.store.ActiveTodoCounts(ctx, laneID)
	out := make([]ProjectSummary, 0, len(ps))
	for _, p := range ps {
		sum := ProjectSummary{
			ID: p.ID, Name: p.Name, Summary: p.Summary(), TodoCounts: todoCounts[p.ID],
			Revision: p.Revision, UpdatedAt: p.UpdatedAt.UTC(),
			UpdatedBy: resolveActorName(actorNames, p.UpdatedBy),
			Locations: make([]mcp.LocationView, 0, len(p.Locations)),
		}
		for _, loc := range p.Locations {
			lv := mcp.LocationView{MachineID: loc.MachineID, Path: loc.Path}
			if v, ok := byID[loc.MachineID]; ok {
				lv.MachineName, lv.Online = v.Name, v.Online
			} else {
				lv.MachineName, lv.Removed = cmp.Or(removedNames[loc.MachineID], loc.MachineID), true
			}
			sum.Locations = append(sum.Locations, lv)
		}
		out = append(out, sum)
	}
	return out, nil
}

func (s *Server) apiListProjects(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	out, err := s.projectSummaries(r.Context(), l.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) projectView(ctx context.Context, p store.Project) ProjectView {
	p.CreatedAt, p.UpdatedAt = p.CreatedAt.UTC(), p.UpdatedAt.UTC()
	todoCounts, _, _ := s.store.ActiveTodoCounts(ctx, p.LaneID)
	names := s.actorNamesMap(ctx, p.LaneID, []string{p.UpdatedBy})
	return ProjectView{
		Project:       p,
		Locations:     s.inspectLocations(ctx, p.LaneID, p.Locations),
		TodoCounts:    todoCounts[p.ID],
		UpdatedByName: resolveActorName(names, p.UpdatedBy),
	}
}

func (s *Server) apiGetProject(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	p, err := s.store.GetProject(r.Context(), l.ID, r.PathValue("project"))
	if !s.projectErr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, s.projectView(r.Context(), p))
}

// laneMachineIDs returns the IDs of the lane's current machines.
func (s *Server) laneMachineIDs(ctx context.Context, laneID string) (map[string]bool, error) {
	views, err := s.machineViews(ctx, laneID)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(views))
	for _, v := range views {
		ids[v.ID] = true
	}
	return ids, nil
}

var errUnknownMachine = errors.New("a location names a machine that is not in this lane")

// checkLocations makes sure every location names a machine of the lane.
func (s *Server) checkLocations(ctx context.Context, laneID string, locs []store.Location) error {
	ids, err := s.laneMachineIDs(ctx, laneID)
	if err != nil {
		return err
	}
	for _, l := range locs {
		if !ids[l.MachineID] {
			return errUnknownMachine
		}
	}
	return nil
}

func (s *Server) apiCreateProject(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	var body projectBody
	if !decode(w, r, &body) {
		return
	}
	p := store.Project{}
	if body.Name != nil {
		p.Name = *body.Name
	}
	if body.Context != nil {
		p.Context = *body.Context
	}
	if body.Locations != nil {
		p.Locations = *body.Locations
		if err := s.checkLocations(r.Context(), l.ID, p.Locations); err != nil {
			writeError(w, http.StatusBadRequest, "%v", err)
			return
		}
	}
	p, err := s.store.CreateProject(r.Context(), l.ID, p, "admin")
	if !s.projectErr(w, err) {
		return
	}
	s.audit(r.Context(), store.AuditEntry{LaneID: l.ID, Actor: "admin", Action: "project.create", Detail: map[string]any{"name": p.Name, "revision": p.Revision}, Result: "ok"})
	writeJSON(w, http.StatusCreated, s.projectView(r.Context(), p))
}

func (s *Server) apiUpdateProject(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	var body projectBody
	if !decode(w, r, &body) {
		return
	}
	// Looked up before the update, whose callback must not use the store.
	members, err := s.laneMachineIDs(r.Context(), l.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	var before store.Project
	p, err := s.store.UpdateProject(r.Context(), l.ID, r.PathValue("project"), body.BaseRevision, "admin", func(p *store.Project) error {
		before = *p
		before.Locations = append([]store.Location(nil), p.Locations...)
		if body.Name != nil {
			p.Name = *body.Name
		}
		if body.Context != nil {
			p.Context = *body.Context
		}
		if body.Locations != nil {
			// Locations the project already has may be on machines that have
			// since left the lane; only new ones must name a current machine.
			for _, loc := range *body.Locations {
				loc.Path = strings.TrimSpace(loc.Path)
				if !slices.Contains(before.Locations, loc) && !members[loc.MachineID] {
					return errUnknownMachine
				}
			}
			p.Locations = *body.Locations
		}
		return nil
	})
	if errors.Is(err, store.ErrStale) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "project": s.projectView(r.Context(), p)})
		return
	}
	if !s.projectErr(w, err) {
		return
	}
	if p.Revision != before.Revision {
		if changed := projectChanges(before, p); len(changed) > 0 {
			s.audit(r.Context(), store.AuditEntry{LaneID: l.ID, Actor: "admin", Action: "project.update",
				Detail: map[string]any{"name": p.Name, "revision": p.Revision, "changes": strings.Join(changed, ", ")}, Result: "ok"})
		}
	}
	writeJSON(w, http.StatusOK, s.projectView(r.Context(), p))
}

func (s *Server) apiDeleteProject(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	p, err := s.store.GetProject(r.Context(), l.ID, r.PathValue("project"))
	if !s.projectErr(w, err) {
		return
	}
	if err := s.store.DeleteProject(r.Context(), l.ID, p.ID); !s.projectErr(w, err) {
		return
	}
	s.audit(r.Context(), store.AuditEntry{LaneID: l.ID, Actor: "admin", Action: "project.delete", Detail: map[string]any{"name": p.Name}, Result: "ok"})
	w.WriteHeader(http.StatusNoContent)
}

// ProjectRevisionView is a kept revision, with the name of who made it.
type ProjectRevisionView struct {
	store.ProjectRevision
	UpdatedByName string `json:"updated_by_name"`
}

func (s *Server) apiProjectRevisions(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lane(w, r)
	if !ok {
		return
	}
	p, err := s.store.GetProject(r.Context(), l.ID, r.PathValue("project"))
	if !s.projectErr(w, err) {
		return
	}
	revs, err := s.store.ProjectRevisions(r.Context(), p.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	actors := make([]string, len(revs))
	for i, rev := range revs {
		actors[i] = rev.UpdatedBy
	}
	names := s.actorNamesMap(r.Context(), l.ID, actors)
	out := make([]ProjectRevisionView, len(revs))
	for i, rev := range revs {
		rev.UpdatedAt = rev.UpdatedAt.UTC()
		out[i] = ProjectRevisionView{ProjectRevision: rev, UpdatedByName: resolveActorName(names, rev.UpdatedBy)}
	}
	writeJSON(w, http.StatusOK, out)
}

// projectChanges names what differs between two versions of a project.
func projectChanges(a, b store.Project) []string {
	var out []string
	if a.Name != b.Name {
		out = append(out, "renamed")
	}
	if a.Context != b.Context {
		out = append(out, "context")
	}
	if !slices.Equal(a.Locations, b.Locations) {
		out = append(out, "locations")
	}
	return out
}

// projectErr writes the response for a project store error and reports
// whether the request may continue.
func (s *Server) projectErr(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "project not found")
	case errors.Is(err, store.ErrStale):
		writeError(w, http.StatusConflict, "%v", err)
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, "%v", err)
	default:
		writeError(w, http.StatusBadRequest, "%v", err)
	}
	return false
}
