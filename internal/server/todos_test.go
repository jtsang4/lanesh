package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jtsang4/lanesh/internal/mcp"
	"github.com/jtsang4/lanesh/internal/store"
)

func TestTodosEndToEnd(t *testing.T) {
	h := newHarness(t)
	sA := h.mcpClient(h.access)

	// Issue a second access key to test multi-agent claiming warnings.
	var keyB struct {
		Token string `json:"token"`
	}
	h.api(http.MethodPost, "/api/v1/lanes/"+h.laneID+"/keys", map[string]any{"kind": "access", "name": "codex"}, &keyB, http.StatusCreated)
	sB := h.mcpClient(keyB.Token)

	// Empty state.
	mustContain(t, "empty todos", mustCall(t, sA, "get_todo", nil), "no active todos in this lane")

	// Create a project first.
	mustCall(t, sA, "update_project", map[string]any{"project": "storefront", "create": true, "context": "# Storefront\nShop app."})

	// Agent A creates a project todo and a lane-inbox todo.
	out := mustCall(t, sA, "update_todo", map[string]any{
		"project":  "storefront",
		"title":    "Add SSE auto-reconnect",
		"priority": "high",
		"tags":     []string{"infra", "SSE"},
		"body":     "## Goal\nReconnect dropped event streams.\n\n- [ ] Add backoff\n- [ ] Add tests",
	})
	mustContain(t, "create #1", out, `created todo #1 in project "storefront" (revision 1): Add SSE auto-reconnect`)

	out = mustCall(t, sA, "update_todo", map[string]any{
		"title": "Upgrade build-box CUDA",
	})
	mustContain(t, "create #2 inbox", out, `created todo #2 in lane inbox (revision 1): Upgrade build-box CUDA`, "Tip: add goal")

	// get_project shows active todos inline, and Instructions reflect active todo counts.
	projOut := mustCall(t, sA, "get_project", map[string]any{"project": "storefront"})
	mustContain(t, "project inline todos", projOut, "Active todos (1):", "#1 [open] [high] Add SSE auto-reconnect (0/2) #infra #sse")
	mustContain(t, "project list count", mustCall(t, sA, "get_project", nil), "- storefront (1 todo): Shop app.")

	sFresh := h.mcpClient(h.access)
	if instr := sFresh.InitializeResult().Instructions; !strings.Contains(instr, "Projects: storefront (1 todo)") {
		t.Fatalf("expected active todo count in instructions, got:\n%s", instr)
	}

	// Agent A claims #1 and checks off first checklist item + appends progress note.
	out = mustCall(t, sA, "update_todo", map[string]any{
		"id":       "1",
		"status":   "in_progress",
		"old_text": "- [ ] Add backoff",
		"new_text": "- [x] Add backoff",
		"note":     "Started implementation on macbook-pro",
	})
	mustContain(t, "claim and edit", out, "todo #1 saved (revision 2): status open -> in_progress, body edited, note added", "[lanesh] begin diff", "-- [ ] Add backoff", "+- [x] Add backoff")

	// Agent B touches #1 while Agent A has it in_progress -> receives explicit claim warning.
	out = mustCall(t, sB, "update_todo", map[string]any{
		"id":   "#1",
		"note": "Heads up, I also touched sse.go",
	})
	mustContain(t, "claim warning", out, "todo #1 saved (revision 2): note added", "was already in_progress (claimed by a")

	// Consumer GET /projects returns the same non-zero todo_counts as Admin GET /projects.
	var adminProjects, consumerProjects []ProjectSummary
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/projects", nil, &adminProjects, http.StatusOK)
	h.consumer(http.MethodGet, "/projects", h.access, nil, &consumerProjects, http.StatusOK)
	if len(adminProjects) != 1 || len(consumerProjects) != 1 ||
		consumerProjects[0].TodoCounts.Active != 1 || consumerProjects[0].TodoCounts.InProgress != 1 ||
		consumerProjects[0].TodoCounts != adminProjects[0].TodoCounts {
		t.Fatalf("consumer/admin project todo_counts mismatch: consumer=%+v admin=%+v", consumerProjects, adminProjects)
	}

	// Body full replace requires revision and rejects stale revision.
	if _, errText := call(t, sA, "update_todo", map[string]any{"id": "1", "body": "replace without rev"}); !strings.Contains(errText, "needs the revision") {
		t.Fatalf("expected revision requirement, got: %q", errText)
	}
	if _, errText := call(t, sA, "update_todo", map[string]any{"id": "1", "body": "stale", "revision": 1}); !strings.Contains(errText, "changed since that revision") {
		t.Fatalf("expected stale error, got: %q", errText)
	}

	// Read full details via get_todo(id=1).
	detailOut := mustCall(t, sA, "get_todo", map[string]any{"id": "1"})
	mustContain(t, "detail", detailOut,
		`[lanesh] todo #1 "Add SSE auto-reconnect" (revision 2)`,
		"Project: storefront",
		"Status: in_progress (claimed by a",
		"Checklist: 1/2 done",
		"- [x] Add backoff",
		"Notes (2):",
		"Started implementation on macbook-pro",
		"Heads up, I also touched sse.go",
	)

	// Filtering via get_todo list.
	mustContain(t, "list by project", mustCall(t, sA, "get_todo", map[string]any{"project": "storefront"}),
		"1 todo (active) in project \"storefront\":", "#1 [in_progress · a] [high] Add SSE auto-reconnect (1/2) #infra #sse (2 notes)")
	mustContain(t, "list inbox", mustCall(t, sA, "get_todo", map[string]any{"project": "none"}),
		"1 todo (active) in lane inbox", "#2 [open] Upgrade build-box CUDA")
	mustContain(t, "list by tag", mustCall(t, sA, "get_todo", map[string]any{"tag": "sse"}), "#1 [in_progress")
	mustContain(t, "list by query", mustCall(t, sA, "get_todo", map[string]any{"query": "CUDA"}), "#2 [open] Upgrade build-box CUDA")

	// Mark #1 done with closing note; verify active list no longer includes it, done list does.
	mustContain(t, "complete #1", mustCall(t, sA, "update_todo", map[string]any{
		"id": "1", "status": "done", "note": "Merged in commit abc1234",
	}), "status in_progress -> done, note added")
	mustContain(t, "done list", mustCall(t, sA, "get_todo", map[string]any{"status": "done"}), "#1 [done]")

	// Admin API: list, pagination header, patch with 409 conflict, revisions, notes, delete.
	base := "/api/v1/lanes/" + h.laneID + "/todos"
	var list []TodoView
	h.api(http.MethodGet, base+"?status=all", nil, &list, http.StatusOK)
	if len(list) != 2 {
		t.Fatalf("admin list len = %d, want 2", len(list))
	}

	var detail TodoDetailView
	h.api(http.MethodGet, base+"/1", nil, &detail, http.StatusOK)
	if detail.Number != 1 || detail.Status != store.TodoDone || len(detail.Notes) != 3 {
		t.Fatalf("admin detail: %+v", detail)
	}

	// Stale base_revision returns 409 with latest todo payload.
	h.api(http.MethodPatch, base+"/1", map[string]any{"body": "conflict", "base_revision": 1}, nil, http.StatusConflict)
	h.api(http.MethodPatch, base+"/1", map[string]any{"title": "Add SSE reconnect v2", "base_revision": detail.Revision}, &detail, http.StatusOK)
	if detail.Title != "Add SSE reconnect v2" || detail.Revision != 4 {
		t.Fatalf("admin patch: %+v", detail)
	}

	// Revision history captured creation (rev 1), body edit (rev 2), title edit (rev 4); skipped status-only rev 3.
	var revs []TodoRevisionView
	h.api(http.MethodGet, base+"/1/revisions", nil, &revs, http.StatusOK)
	if len(revs) != 3 || revs[0].Revision != 4 || revs[1].Revision != 2 || revs[2].Revision != 1 {
		t.Fatalf("unexpected todo revisions: %+v", revs)
	}

	// Blank note with status change must return 400 and leave todo untouched.
	h.api(http.MethodPost, base+"/2/notes", map[string]any{"body": "   ", "status": "done"}, nil, http.StatusBadRequest)
	h.api(http.MethodGet, base+"/2", nil, &detail, http.StatusOK)
	if detail.Status != store.TodoOpen || detail.Revision != 1 || len(detail.Notes) != 0 {
		t.Fatalf("blank note mutated todo #2: %+v", detail)
	}

	// Admin note add + delete.
	h.api(http.MethodPost, base+"/2/notes", map[string]any{"body": "Blocked on maintenance window", "status": "blocked"}, &detail, http.StatusCreated)
	if detail.Status != store.TodoBlocked || len(detail.Notes) != 1 {
		t.Fatalf("admin add note+status: %+v", detail)
	}
	h.api(http.MethodDelete, base+"/2/notes/"+detail.Notes[0].ID, nil, nil, http.StatusNoContent)

	// Consumer API: list, get, update.
	req, _ := http.NewRequest(http.MethodGet, h.http.URL+"/lanes/"+h.laneID+"/v1/todos?status=active", nil)
	req.Header.Set("Authorization", "Bearer "+h.access)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Total-Count") != "1" {
		t.Fatalf("consumer list status=%d total=%q", resp.StatusCode, resp.Header.Get("X-Total-Count"))
	}

	updBody, _ := json.Marshal(map[string]any{"id": "2", "status": "open", "note": "Maintenance window confirmed"})
	req2, _ := http.NewRequest(http.MethodPost, h.http.URL+"/lanes/"+h.laneID+"/v1/todos/update", bytes.NewReader(updBody))
	req2.Header.Set("Authorization", "Bearer "+h.access)
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("consumer update status=%d", resp2.StatusCode)
	}

	// Consumer whole-body replacement with negative revision must fail without overwriting.
	negBody, _ := json.Marshal(map[string]any{"id": "2", "body": "overwritten", "revision": -1})
	reqNeg, _ := http.NewRequest(http.MethodPost, h.http.URL+"/lanes/"+h.laneID+"/v1/todos/update", bytes.NewReader(negBody))
	reqNeg.Header.Set("Authorization", "Bearer "+h.access)
	reqNeg.Header.Set("Content-Type", "application/json")
	respNeg, err := http.DefaultClient.Do(reqNeg)
	if err != nil {
		t.Fatal(err)
	}
	_ = respNeg.Body.Close()
	if respNeg.StatusCode != http.StatusBadRequest {
		t.Fatalf("consumer negative revision status=%d, want 400", respNeg.StatusCode)
	}
	h.api(http.MethodGet, base+"/2", nil, &detail, http.StatusOK)
	if detail.Body == "overwritten" {
		t.Fatalf("consumer negative revision overwrote todo body: %+v", detail)
	}

	// Admin delete + verify audit log recorded todo actions.
	h.api(http.MethodDelete, base+"/2", nil, nil, http.StatusNoContent)
	h.api(http.MethodGet, base+"/2", nil, nil, http.StatusNotFound)

	var audits []map[string]any
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/audit?action=todo.delete", nil, &audits, http.StatusOK)
	if len(audits) != 1 {
		t.Fatalf("expected 1 todo.delete audit entry, got %d", len(audits))
	}
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/audit?action=todo.note", nil, &audits, http.StatusOK)
	if len(audits) != 1 {
		t.Fatalf("expected 1 todo.note audit entry, got %d", len(audits))
	}
}

func TestTodoSectionsEditsAndAtomicCreate(t *testing.T) {
	h := newHarness(t)
	s := h.mcpClient(h.access)

	// Atomic create + invalid note (> MaxTodoNote) must NOT leave an orphan todo behind.
	if _, errText := call(t, s, "update_todo", map[string]any{
		"title": "Should not exist",
		"note":  strings.Repeat("x", store.MaxTodoNote+1),
	}); !strings.Contains(errText, "limit is") {
		t.Fatalf("expected note limit error, got: %q", errText)
	}
	if _, errText := call(t, s, "get_todo", map[string]any{"id": "1"}); !strings.Contains(errText, "no todo") {
		t.Fatalf("failed create+note must not create todo #1, got: %q", errText)
	}

	// Create a large CJK todo with a 6KB note (> old 4KB cap, < new 12KB cap).
	longBody := "## Scope\n第一段核心目标摘要。\n\n" + strings.Repeat("中文详情行：说明上下文链路与验收口径。\n", 260)
	mustContain(t, "create #1", mustCall(t, s, "update_todo", map[string]any{
		"title": "Large CJK spec todo",
		"body":  longBody,
		"note":  strings.Repeat("汉", 2000),
	}), "created todo #1")

	// List view includes compact body summary snippet.
	mustContain(t, "list summary", mustCall(t, s, "get_todo", nil), "Large CJK spec todo", "第一段核心目标摘要")

	// Batch atomic edits return a compact unified diff.
	editOut := mustCall(t, s, "update_todo", map[string]any{
		"id": "1",
		"edits": []map[string]string{
			{"old_text": "## Scope", "new_text": "## Scope & Goals"},
			{"old_text": "第一段核心目标摘要。", "new_text": "第一段核心目标摘要（已更新）。"},
		},
		"note": "Second progress note after batch edit",
	})
	mustContain(t, "batch edit diff", editOut, "todo #1 saved (revision 2): body edited, note added", "[lanesh] begin diff", "-## Scope", "+## Scope & Goals", "+第一段核心目标摘要（已更新）。")

	// Default get_todo(id) stays under 10KB inline ceiling and provides continuation hints.
	allOut := mustCall(t, s, "get_todo", map[string]any{"id": "1"})
	if len(allOut) > 10_000 {
		t.Fatalf("get_todo(all) exceeded 10KB inline ceiling: %d bytes", len(allOut))
	}
	mustContain(t, "large todo all pagination hints", allOut, `section="body"`, "Second progress note")

	// section=meta, section=body, and section=notes (forward & negative tail) all work.
	metaOut := mustCall(t, s, "get_todo", map[string]any{"id": "1", "section": "meta"})
	mustContain(t, "todo meta", metaOut, `section="body"`, "Notes: 2; latest", "Second progress note")
	bodyPage := mustCall(t, s, "get_todo", map[string]any{"id": "1", "section": "body", "offset": 4000, "limit": 2000})
	mustContain(t, "todo body page", bodyPage, "begin body (bytes ", "中文详情行")
	negLimitBody := mustCall(t, s, "get_todo", map[string]any{"id": "1", "section": "body", "limit": -1})
	if len(negLimitBody) > 10_000 {
		t.Fatalf("get_todo(section=body, limit=-1) bypassed inline budget: %d bytes", len(negLimitBody))
	}
	notesEarly := mustCall(t, s, "get_todo", map[string]any{"id": "1", "section": "notes", "offset": 0, "limit": 1})
	mustContain(t, "todo earliest note reachable", notesEarly, "Notes (1-1 of 2):", "汉汉汉", "1 more note;", `section="notes", offset=1`)
	notesLatest := mustCall(t, s, "get_todo", map[string]any{"id": "1", "section": "notes", "offset": -1})
	mustContain(t, "todo tail note", notesLatest, "Notes (2-2 of 2):", "Second progress note", "1 earlier note before index 1", `offset=0`)

	// Admin API accepts full-size JSON-escaped 40 KiB body + 12 KiB note (> old 64 KiB cap).
	escapedBody := strings.Repeat("a\n", store.MaxTodoBody/2)
	escapedNote := strings.Repeat("b\"", store.MaxTodoNote/2)
	h.api(http.MethodPost, "/api/v1/lanes/"+h.laneID+"/todos", map[string]any{
		"title": "Max-sized escaped todo via Admin API",
		"body":  escapedBody,
		"note":  escapedNote,
	}, nil, http.StatusCreated)
}

func TestTodoUpdateParity(t *testing.T) {
	h := newHarness(t)
	sA := h.mcpClient(h.access)

	var keyB struct {
		Token string `json:"token"`
	}
	h.api(http.MethodPost, "/api/v1/lanes/"+h.laneID+"/keys", map[string]any{"kind": "access", "name": "codex"}, &keyB, http.StatusCreated)
	sB := h.mcpClient(keyB.Token)

	mustCall(t, sA, "update_project", map[string]any{"project": "alpha", "create": true, "context": "# Alpha"})

	// Create via consumer API (1 todo.create audit entry).
	proj := "alpha"
	var td TodoDetailView
	h.consumer(http.MethodPost, "/todos/update", h.access, mcp.UpdateTodoInput{
		Project: &proj,
		Title:   "Parity task",
		Status:  store.TodoInProgress,
		Body:    "line one\nline two\n",
	}, &td, http.StatusCreated)
	if td.Number != 1 || td.Revision != 1 || td.ProjectName != "alpha" {
		t.Fatalf("create = %+v", td)
	}

	// Unknown project: consumer returns 400; MCP lists available projects.
	missingProj := "missing"
	h.consumer(http.MethodPost, "/todos/update", h.access, mcp.UpdateTodoInput{
		Title:   "Bad proj",
		Project: &missingProj,
	}, nil, http.StatusBadRequest)
	if _, errText := call(t, sA, "update_todo", map[string]any{"title": "Bad proj", "project": "missing"}); !strings.Contains(errText, `no project "missing" (projects: alpha)`) {
		t.Fatalf("mcp unknown project err = %q", errText)
	}

	// Update via MCP by second agent: body edit + diff + claim warning (1 todo.update audit entry).
	editOut := mustCall(t, sB, "update_todo", map[string]any{
		"id":       "1",
		"old_text": "line two",
		"new_text": "line TWO",
	})
	mustContain(t, "mcp body edit + claim warning", editOut, "todo #1 saved (revision 2): body edited", "-line two", "+line TWO", "was already in_progress (claimed by a")

	// Note-only update via consumer API logs todo.note without bumping revision.
	h.consumer(http.MethodPost, "/todos/update", h.access, mcp.UpdateTodoInput{
		ID:   "1",
		Note: "progress note",
	}, &td, http.StatusOK)
	if td.Revision != 2 || len(td.Notes) != 1 {
		t.Fatalf("note-only update = %+v", td)
	}

	// No-op update via consumer API does not bump revision or add an audit entry.
	h.consumer(http.MethodPost, "/todos/update", h.access, mcp.UpdateTodoInput{
		ID:    "1",
		Title: "Parity task ",
	}, &td, http.StatusOK)
	if td.Revision != 2 {
		t.Fatalf("no-op bumped revision: %+v", td)
	}

	// Stale revision via consumer API returns 409 Conflict (1 error todo.update audit entry).
	h.consumer(http.MethodPost, "/todos/update", h.access, mcp.UpdateTodoInput{
		ID:       "1",
		Body:     "stale",
		Revision: 1,
	}, nil, http.StatusConflict)

	var creates, updates, notes []map[string]any
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/audit?action=todo.create", nil, &creates, http.StatusOK)
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/audit?action=todo.update", nil, &updates, http.StatusOK)
	h.api(http.MethodGet, "/api/v1/lanes/"+h.laneID+"/audit?action=todo.note", nil, &notes, http.StatusOK)
	if len(creates) != 1 || len(updates) != 2 || len(notes) != 1 {
		t.Fatalf("audit counts: create=%d (want 1) update=%d (want 2) note=%d (want 1)", len(creates), len(updates), len(notes))
	}
	if !strings.HasPrefix(updates[0]["result"].(string), "error:") || updates[1]["result"] != "ok" {
		t.Fatalf("unexpected todo.update audit entries: %v", updates)
	}
}
