package server

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jtsang4/lanesh/internal/mcp"
	"github.com/jtsang4/lanesh/internal/protocol"
	"github.com/jtsang4/lanesh/internal/store"
)

func TestProjects(t *testing.T) {
	h := newHarness(t)
	a := h.startMachine("alpha", true)
	h.startMachine("gamma", false)
	repo := filepath.Join(a.home, "code", "app")
	for path, content := range map[string]string{
		".git/HEAD":            "ref: refs/heads/main\n",
		".git/refs/heads/main": "1234567890abcdef1234567890abcdef12345678\n",
		"AGENTS.md":            "# rules\n",
	} {
		full := filepath.Join(repo, filepath.FromSlash(path))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linkedPath := filepath.Join(a.home, "link-app")
	hasSymlink := os.Symlink(repo, linkedPath) == nil
	s := h.mcpClient(h.access)

	out := mustCall(t, s, "get_project", nil)
	mustContain(t, "no projects", out, "no projects yet")

	addLocs := []map[string]string{{"machine": "alpha", "path": "~/code/app"}, {"machine": "gamma", "path": "/srv/app"}}
	if hasSymlink {
		addLocs = append(addLocs, map[string]string{"machine": "alpha", "path": "~/link-app"})
	}
	out = mustCall(t, s, "update_project", map[string]any{
		"project": "App", "create": true,
		"context":       "# App\nThe web app for customers.\n\n## Rules\n- New work in a git worktree.\n\n## Status\nLogin page in progress.",
		"add_locations": addLocs,
	})
	mustContain(t, "create", out, `created project "App" (revision 1)`)
	if _, errText := call(t, s, "update_project", map[string]any{"project": "app", "create": true}); !strings.Contains(errText, "already exists") {
		t.Fatalf("duplicate create: %q", errText)
	}

	out = mustCall(t, s, "get_project", map[string]any{"project": "app"})
	mustContain(t, "get", out,
		`[lanesh] project "App" (revision 1, updated `, "by a)",
		"git, branch main (1234567); has AGENTS.md",
		"read it before working there",
		"- gamma /srv/app: the machine does not allow file access; not checked",
		"[lanesh] begin context\n# App\nThe web app for customers.", "[lanesh] end context", "revision 1")
	if hasSymlink {
		canonicalRepo, _ := filepath.EvalSymlinks(repo)
		mustContain(t, "symlink real path", out, "- alpha ~/link-app (real path: "+canonicalRepo+"): git, branch main (1234567)")
	}

	// Edits: replace a unique snippet, batch atomic edits with diff, append, whole replacement with a revision.
	mustContain(t, "edit", mustCall(t, s, "update_project", map[string]any{
		"project": "App", "old_text": "Login page in progress.", "new_text": "Login done; billing next.",
	}), "revision 2: context edited", "[lanesh] begin diff", "-Login page in progress.", "+Login done; billing next.")
	mustContain(t, "batch edits", mustCall(t, s, "update_project", map[string]any{
		"project": "App",
		"edits": []map[string]string{
			{"old_text": "The web app for customers.", "new_text": "The web app for all customers."},
			{"old_text": "billing next.", "new_text": "billing live."},
		},
	}), "revision 3: context edited", "[lanesh] begin diff", "+The web app for all customers.", "+Login done; billing live.")
	mustContain(t, "append", mustCall(t, s, "update_project", map[string]any{
		"project": "App", "new_text": "Staging: https://staging.example.com",
	}), "revision 4: context appended")
	if _, errText := call(t, s, "update_project", map[string]any{"project": "App", "old_text": "nothing like this", "new_text": "x"}); !strings.Contains(errText, "occurs 0 times") {
		t.Fatalf("missing old_text: %q", errText)
	}
	if _, errText := call(t, s, "update_project", map[string]any{"project": "App", "context": "# App"}); !strings.Contains(errText, "needs the revision") {
		t.Fatalf("whole context without revision: %q", errText)
	}
	if _, errText := call(t, s, "update_project", map[string]any{"project": "App", "context": "# App", "revision": 1}); !strings.Contains(errText, "changed since that revision") {
		t.Fatalf("stale revision: %q", errText)
	}
	mustContain(t, "remove location", mustCall(t, s, "update_project", map[string]any{
		"project": "App", "remove_locations": []map[string]string{{"machine": "gamma", "path": "/srv/app"}},
	}), "revision 5: 1 location removed")
	if _, errText := call(t, s, "get_project", map[string]any{"project": "nope"}); !strings.Contains(errText, `no project "nope" (projects: App)`) {
		t.Fatalf("unknown project: %q", errText)
	}

	// Instructions name the projects; listing them shows their summaries.
	s2 := h.mcpClient(h.access)
	if instr := s2.InitializeResult().Instructions; !strings.HasSuffix(instr, "\n\nProjects: App") {
		t.Fatalf("instructions: %s", instr)
	}
	mustContain(t, "list", mustCall(t, s2, "get_project", nil), "- App: The web app for all customers.")

	// Admin API: the same project, a conflict on a stale base, history.
	base := "/api/v1/lanes/" + h.laneID + "/projects"
	var view struct {
		store.Project
		Locations     []mcp.LocationView `json:"locations"`
		UpdatedByName string             `json:"updated_by_name"`
	}
	h.api(http.MethodGet, base+"/app", nil, &view, http.StatusOK)
	wantLocs := 1
	if hasSymlink {
		wantLocs = 2
	}
	if view.Revision != 5 || len(view.Locations) != wantLocs || view.Locations[0].Info == nil || view.Locations[0].Info.Branch != "main" || view.Locations[0].Info.Commit != "1234567" || view.UpdatedByName != "a" {
		t.Fatalf("admin view: %+v", view)
	}
	if hasSymlink && view.Locations[1].Info.RealPath == "" {
		t.Fatalf("expected real_path on symlink location: %+v", view.Locations[1].Info)
	}
	h.api(http.MethodPatch, base+"/"+view.ID, map[string]any{"context": "x", "base_revision": 4}, nil, http.StatusConflict)
	h.api(http.MethodPatch, base+"/"+view.ID, map[string]any{"name": "Shop", "base_revision": 5}, &view, http.StatusOK)
	h.api(http.MethodPatch, base+"/"+view.ID, map[string]any{"locations": []map[string]string{{"machine_id": "mch_nope", "path": "/x"}}}, nil, http.StatusBadRequest)
	var revs []map[string]any
	h.api(http.MethodGet, base+"/shop/revisions", nil, &revs, http.StatusOK)
	if len(revs) != 6 || revs[0]["name"] != "Shop" || revs[5]["updated_by_name"] != "a" {
		t.Fatalf("revisions: %v", revs)
	}
	var list []ProjectSummary
	h.api(http.MethodGet, base, nil, &list, http.StatusOK)
	if len(list) != 1 || list[0].Summary != "The web app for all customers." || list[0].Locations[0].MachineName != "alpha" {
		t.Fatalf("list: %+v", list)
	}
	var audit []map[string]any
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/audit?action=project.update&limit=1", nil, &audit, http.StatusOK)
	if len(audit) != 1 || audit[0]["actor"] != "admin" || audit[0]["detail"].(map[string]any)["changes"] != "renamed" {
		t.Fatalf("audit: %v", audit)
	}
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/audit?action=project.create", nil, &audit, http.StatusOK)
	// The refused duplicate is recorded too, with the name it asked for.
	if len(audit) != 2 || audit[1]["actor_name"] != "a" || audit[0]["detail"].(map[string]any)["name"] != "app" ||
		!strings.HasPrefix(audit[0]["result"].(string), "error") {
		t.Fatalf("create audit: %v", audit)
	}
	h.api(http.MethodDelete, base+"/shop", nil, nil, http.StatusNoContent)
	h.api(http.MethodGet, base+"/shop", nil, nil, http.StatusNotFound)
}

// TestProjectLocationsOnRemovedMachines checks that locations on machines that
// left the lane stay removable, and do not block other changes.
func TestProjectLocationsOnRemovedMachines(t *testing.T) {
	h := newHarness(t)
	h.startMachine("alpha", true)
	h.startMachine("beta", true)
	h.startMachine("delta", true)
	s := h.mcpClient(h.access)
	mustCall(t, s, "update_project", map[string]any{
		"project": "P", "create": true,
		"add_locations": []map[string]string{{"machine": "beta", "path": "/b"}, {"machine": "delta", "path": "/d"}},
	})
	var views []MachineView
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/machines", nil, &views, http.StatusOK)
	ids := map[string]string{}
	for _, v := range views {
		ids[v.Name] = v.ID
		if v.Name != "alpha" {
			h.api(http.MethodDelete, "/api/v1/lanes/"+h.laneID+"/machines/"+v.ID, nil, nil, http.StatusNoContent)
		}
	}
	mustContain(t, "removed machines", mustCall(t, s, "get_project", map[string]any{"project": "P"}),
		"- beta /b: the machine left the lane", "- delta /d: the machine left the lane")

	// The admin API can add a location and drop one while the other stays.
	base := "/api/v1/lanes/" + h.laneID + "/projects/P"
	h.api(http.MethodPatch, base, map[string]any{"locations": []map[string]string{
		{"machine_id": ids["beta"], "path": "/b"}, {"machine_id": ids["alpha"], "path": "/a"},
	}}, nil, http.StatusOK)
	// An agent removes the last one by the machine's (former) name.
	mustContain(t, "remove", mustCall(t, s, "update_project", map[string]any{
		"project": "P", "remove_locations": []map[string]string{{"machine": "beta", "path": "/b"}},
	}), "1 location removed")
	// New locations must still name a machine of the lane.
	h.api(http.MethodPatch, base, map[string]any{"locations": []map[string]string{{"machine_id": ids["delta"], "path": "/d"}}}, nil, http.StatusBadRequest)

	// Changes that change nothing are reported as such and not audited.
	mustContain(t, "no-op rename", mustCall(t, s, "update_project", map[string]any{"project": "P", "rename": "P "}), `project "P" unchanged`)
	mustContain(t, "no-op edit", mustCall(t, s, "update_project", map[string]any{"project": "P", "old_text": "", "new_text": ""}), "unchanged")
	h.api(http.MethodPatch, base, map[string]any{"name": " P"}, nil, http.StatusOK)
	var audit []map[string]any
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/audit?action=project.update", nil, &audit, http.StatusOK)
	if len(audit) != 2 {
		t.Fatalf("project.update entries = %d, want 2: %v", len(audit), audit)
	}
}

func TestInspectCache(t *testing.T) {
	c := newInspectCache(50 * time.Millisecond)
	okInfo := protocol.PathInfo{Path: "/repo", Exists: true, Dir: true, Git: true, Branch: "main"}
	c.put("ln1", "m1", "/repo", okInfo)
	if got, ok := c.get("ln1", "m1", "/repo"); !ok || got.Branch != "main" {
		t.Fatalf("cache hit = %+v, %v", got, ok)
	}
	// Errors are never cached.
	c.put("ln1", "m1", "/bad", protocol.PathInfo{Path: "/bad", Error: "permission denied"})
	if _, ok := c.get("ln1", "m1", "/bad"); ok {
		t.Fatal("error info must not be cached")
	}
	// dropMachine clears only that machine.
	c.put("ln1", "m2", "/repo", okInfo)
	c.dropMachine("ln1", "m1")
	if _, ok := c.get("ln1", "m1", "/repo"); ok {
		t.Fatal("m1 entry should have been dropped")
	}
	if _, ok := c.get("ln1", "m2", "/repo"); !ok {
		t.Fatal("m2 entry should remain")
	}
	// Entries expire after TTL.
	time.Sleep(70 * time.Millisecond)
	if _, ok := c.get("ln1", "m2", "/repo"); ok {
		t.Fatal("expired entry must not be returned")
	}
}

func TestLargeProjectPagination(t *testing.T) {
	h := newHarness(t)
	s := h.mcpClient(h.access)

	bigCtx := "# Big\n" + strings.Repeat("项目架构与规范说明行。\n", 400) + "TAIL_MARKER\n"
	mustCall(t, s, "update_project", map[string]any{"project": "BigProj", "create": true, "context": bigCtx})
	for i := 1; i <= 10; i++ {
		mustCall(t, s, "update_todo", map[string]any{
			"title":   fmt.Sprintf("Active task %d with a fairly descriptive title for budget verification", i),
			"project": "BigProj",
		})
	}
	p1 := mustCall(t, s, "get_project", map[string]any{"project": "BigProj"})
	if len(p1) > 10_000 {
		t.Fatalf("get_project exceeded 10KB inline ceiling with active todos: %d bytes", len(p1))
	}
	mustContain(t, "big project page 1", p1, "begin context (bytes 0-", `get_project(project="BigProj", offset=`, "Active todos (10):", "Active task 10")
	p2 := mustCall(t, s, "get_project", map[string]any{"project": "BigProj", "offset": 7000})
	mustContain(t, "big project page 2", p2, "TAIL_MARKER")
}

func TestProjectUpdateParity(t *testing.T) {
	h := newHarness(t)
	h.startMachine("alpha", true)
	h.startMachine("beta", true)
	s := h.mcpClient(h.access)

	// Create via consumer API (1 project.create audit entry).
	var pv ProjectView
	h.consumer(http.MethodPost, "/projects/update", h.access, mcp.UpdateProjectInput{
		Project:      "parity",
		Create:       true,
		Context:      "Line 1\nLine 2\n",
		AddLocations: []mcp.LocationInput{{Machine: "alpha", Path: "/a"}},
	}, &pv, http.StatusCreated)
	if pv.Revision != 1 || len(pv.Locations) != 1 {
		t.Fatalf("create = %+v", pv)
	}

	// Update via MCP: add location, remove location, edit context (1 project.update audit entry).
	out := mustCall(t, s, "update_project", map[string]any{
		"project":          "parity",
		"old_text":         "Line 2",
		"new_text":         "Line TWO",
		"add_locations":    []map[string]string{{"machine": "beta", "path": "/b"}},
		"remove_locations": []map[string]string{{"machine": "alpha", "path": "/a"}},
	})
	mustContain(t, "mcp update", out, "revision 2: context edited, 1 location removed, 1 location added", "-Line 2", "+Line TWO")

	// No-op update via consumer API does not bump revision or add an audit entry.
	h.consumer(http.MethodPost, "/projects/update", h.access, mcp.UpdateProjectInput{
		Project: "parity",
		Rename:  "parity ",
	}, &pv, http.StatusOK)
	if pv.Revision != 2 {
		t.Fatalf("no-op bumped revision: %+v", pv)
	}

	// Stale revision via consumer API returns 409 Conflict and logs 1 error audit entry.
	h.consumer(http.MethodPost, "/projects/update", h.access, mcp.UpdateProjectInput{
		Project:  "parity",
		Context:  "stale",
		Revision: 1,
	}, nil, http.StatusConflict)

	var createAudits, updateAudits []map[string]any
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/audit?action=project.create", nil, &createAudits, http.StatusOK)
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/audit?action=project.update", nil, &updateAudits, http.StatusOK)
	if len(createAudits) != 1 || len(updateAudits) != 2 {
		t.Fatalf("audit counts: create=%d (want 1) update=%d (want 2): %v", len(createAudits), len(updateAudits), updateAudits)
	}
	if !strings.HasPrefix(updateAudits[0]["result"].(string), "error:") || updateAudits[1]["result"] != "ok" {
		t.Fatalf("unexpected project.update audit entries: %v", updateAudits)
	}
}
