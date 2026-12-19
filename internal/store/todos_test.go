package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestChecklistProgress(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantDone  int
		wantTotal int
	}{
		{
			name: "mixed unordered and fenced blocks",
			body: strings.Join([]string{
				"# Plan",
				"- [x] First task",
				"- [ ] Second task",
				"  * [X] Nested done",
				"  + [ ] Nested open",
				"```markdown",
				"- [ ] Ignored inside code block",
				"- [x] Also ignored",
				"```",
				"~~~",
				"- [ ] Ignored in tilde fence",
				"~~~",
				"- plain bullet",
				"- [x]not a checkbox (no space)",
				"- [ ] Final task",
			}, "\n"),
			wantDone:  2,
			wantTotal: 5,
		},
		{
			name: "ordered nested and repeated tasks",
			body: strings.Join([]string{
				"1. [ ] Same",
				"2) [x] Second ordered",
				"  - [ ] Same",
				"  * [X] Nested checked",
				"1234567890. [ ] Too many digits",
			}, "\n"),
			wantDone:  2,
			wantTotal: 4,
		},
		{
			name: "inline backticks and short tildes do not open fence",
			body: strings.Join([]string{
				"`code`",
				"- [ ] After single backtick",
				"```inline```",
				"- [x] After inline triple backtick",
				"~~strikethrough~~",
				"- [ ] after strike",
				"~approx",
				"- [ ] after tilde",
				"```",
				"- [ ] Inside real fence",
				"```",
				"- [ ] After real fence",
			}, "\n"),
			wantDone:  1,
			wantTotal: 5,
		},
		{
			name:      "CRLF endings",
			body:      "- [ ] One\r\n1. [x] Two\r\n```md\r\n- [ ] Hidden\r\n```\r\n+ [X] Three\r\n",
			wantDone:  2,
			wantTotal: 3,
		},
		{
			name: "malformed markers",
			body: strings.Join([]string{
				"- [] empty",
				"- [ ]no-space",
				"1.[ ] no space after marker",
				"-[ ] no space after dash",
				"- [y] bad mark",
				"- [ ] ",
			}, "\n"),
			wantDone:  0,
			wantTotal: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			done, total := ChecklistProgress(tc.body)
			if done != tc.wantDone || total != tc.wantTotal {
				t.Fatalf("ChecklistProgress = (%d, %d), want (%d, %d)", done, total, tc.wantDone, tc.wantTotal)
			}
		})
	}
}

func createTodo(ctx context.Context, s *Store, laneID string, td Todo, actor string) (Todo, error) {
	created, _, err := s.CreateTodoWithNote(ctx, laneID, td, actor, "")
	return created, err
}

func TestTodos(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	now := time.Unix(1_700_000_000, 0)
	s.now = func() time.Time { return now }

	l, _ := s.CreateLane(ctx, "work")
	other, _ := s.CreateLane(ctx, "other")
	p1, err := s.CreateProject(ctx, l.ID, Project{Name: "storefront"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	p2, err := s.CreateProject(ctx, l.ID, Project{Name: "eval"}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	// Create numbered todos (with and without project).
	t1, err := createTodo(ctx, s, l.ID, Todo{
		ProjectID: p1.ID,
		Title:     "  Add SSE reconnect  ",
		Body:      "- [ ] Wire backoff\n- [x] Add tests",
		Priority:  PriorityHigh,
		Tags:      []string{"#Infra", "SSE", "infra"},
	}, "key_claude")
	if err != nil {
		t.Fatal(err)
	}
	if t1.Number != 1 || t1.Title != "Add SSE reconnect" || t1.Status != TodoOpen || t1.Priority != PriorityHigh ||
		t1.Revision != 1 || t1.ProjectName != "storefront" || len(t1.Tags) != 2 || t1.Tags[0] != "infra" || t1.Tags[1] != "sse" ||
		t1.ChecklistDone != 1 || t1.ChecklistTotal != 2 {
		t.Fatalf("unexpected created todo: %+v", t1)
	}

	now = now.Add(time.Minute)
	t2, err := createTodo(ctx, s, l.ID, Todo{
		Title:  "Upgrade CUDA on build-box",
		Status: TodoInProgress,
		Tags:   []string{"ops"},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if t2.Number != 2 || t2.ProjectID != "" || t2.ClaimedBy != "admin" || t2.StartedAt == nil {
		t.Fatalf("unexpected inbox todo: %+v", t2)
	}

	// Lane isolation: another lane starts its own numbering at #1.
	otherTodo, err := createTodo(ctx, s, other.ID, Todo{Title: "Other lane task"}, "admin")
	if err != nil || otherTodo.Number != 1 {
		t.Fatalf("other lane numbering: %+v %v", otherTodo, err)
	}
	if _, err := s.GetTodo(ctx, other.ID, t1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-lane GetTodo should fail: %v", err)
	}

	// Validation errors.
	for _, bad := range []Todo{
		{Title: "   "},
		{Title: "a\nb"},
		{Title: strings.Repeat("x", MaxTodoTitle+1)},
		{Title: "ok", Body: strings.Repeat("a", MaxTodoBody+1)},
		{Title: "ok", Status: "bogus"},
		{Title: "ok", Priority: "urgent"},
		{Title: "ok", Tags: []string{"bad tag"}},
		{Title: "ok", Tags: []string{strings.Repeat("t", MaxTodoTagLen+1)}},
		{Title: "ok", Tags: []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11"}},
	} {
		if _, err := createTodo(ctx, s, l.ID, bad, "admin"); err == nil {
			t.Errorf("accepted invalid todo %+v", bad)
		}
	}

	// Lookup by number, #number, or ID.
	for _, ref := range []string{"1", "#1", t1.ID} {
		got, err := s.GetTodo(ctx, l.ID, ref)
		if err != nil || got.ID != t1.ID {
			t.Fatalf("GetTodo(%q) = %+v, %v", ref, got, err)
		}
	}

	// Status transition + atomic note + claiming.
	now = now.Add(time.Minute)
	t1u, note1, err := s.UpdateTodo(ctx, l.ID, "#1", 1, "key_codex", "Picked up on build-box", func(td *Todo) error {
		td.Status = TodoInProgress
		return nil
	})
	if err != nil || t1u.Revision != 2 || t1u.ClaimedBy != "key_codex" || t1u.StartedAt == nil || note1 == nil || t1u.NoteCount != 1 {
		t.Fatalf("transition to in_progress: %+v note=%+v err=%v", t1u, note1, err)
	}

	// Stale revision and negative revision rejected without mutating state.
	if _, _, err := s.UpdateTodo(ctx, l.ID, "#1", 1, "admin", "", func(td *Todo) error {
		td.Title = "stale"
		return nil
	}); !errors.Is(err, ErrTodoStale) {
		t.Fatalf("expected ErrTodoStale, got %v", err)
	}
	if _, _, err := s.UpdateTodo(ctx, l.ID, "#1", -1, "admin", "", func(td *Todo) error {
		td.Title = "neg"
		return nil
	}); err == nil {
		t.Fatal("negative base must be rejected")
	}
	if _, _, err := s.CreateTodoWithNote(ctx, l.ID, Todo{Title: "blank note"}, "admin", "   "); err == nil {
		t.Fatal("whitespace-only note on create must be rejected")
	}
	if _, _, err := s.UpdateTodo(ctx, l.ID, "#1", 0, "admin", "   ", func(td *Todo) error {
		td.Title = "mutated"
		return nil
	}); err == nil {
		t.Fatal("whitespace-only note on update must be rejected")
	}
	if got, err := s.GetTodo(ctx, l.ID, "#1"); err != nil || got.Revision != 2 || got.Title != "Add SSE reconnect" {
		t.Fatalf("todo mutated after rejected updates: %+v %v", got, err)
	}

	// Note-only update does NOT bump revision, so base=2 still succeeds afterward.
	now = now.Add(time.Minute)
	t1n, note2, err := s.UpdateTodo(ctx, l.ID, "1", 0, "key_codex", "Halfway done", nil)
	if err != nil || note2 == nil || t1n.Revision != 2 || t1n.NoteCount != 2 || note2.Body != "Halfway done" {
		t.Fatalf("note-only update: %+v note=%+v err=%v", t1n, note2, err)
	}

	// Body edit with base=2 still works and saves a revision snapshot.
	now = now.Add(time.Minute)
	t1b, _, err := s.UpdateTodo(ctx, l.ID, "1", 2, "admin", "", func(td *Todo) error {
		td.Body = "- [x] Wire backoff\n- [x] Add tests"
		return nil
	})
	if err != nil || t1b.Revision != 3 || t1b.ChecklistDone != 2 {
		t.Fatalf("body edit after note: %+v err=%v", t1b, err)
	}

	// Revision history keeps only title/body changes (rev 1 and rev 3; rev 2 was status-only).
	revs, err := s.TodoRevisions(ctx, t1.ID)
	if err != nil || len(revs) != 2 || revs[0].Revision != 3 || revs[1].Revision != 1 {
		t.Fatalf("revisions: %+v err=%v", revs, err)
	}

	// History cap keeps the last TodoHistoryLimit body revisions even across status changes.
	for i := range TodoHistoryLimit + 3 {
		now = now.Add(time.Second)
		if _, _, err := s.UpdateTodo(ctx, l.ID, t1.ID, 0, "admin", "", func(td *Todo) error {
			td.Body = strings.Repeat("b", i+1)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	revs, err = s.TodoRevisions(ctx, t1.ID)
	if err != nil || len(revs) != TodoHistoryLimit || len(revs[0].Body) != TodoHistoryLimit+3 {
		t.Fatalf("history cap: len=%d top=%+v err=%v", len(revs), revs[0], err)
	}

	// Notes chronological order and delete.
	notes, err := s.ListTodoNotes(ctx, t1.ID)
	if err != nil || len(notes) != 2 || notes[0].Body != "Picked up on build-box" || notes[1].Body != "Halfway done" {
		t.Fatalf("notes: %+v err=%v", notes, err)
	}
	if err := s.DeleteTodoNote(ctx, t1.ID, notes[0].ID); err != nil {
		t.Fatal(err)
	}

	// Transition to done clears claim and sets completed_at; reopen clears completed_at.
	now = now.Add(time.Minute)
	t1d, _, err := s.UpdateTodo(ctx, l.ID, "1", 0, "admin", "", func(td *Todo) error {
		td.Status = TodoDone
		return nil
	})
	if err != nil || t1d.ClaimedBy != "" || t1d.CompletedAt == nil {
		t.Fatalf("done transition: %+v err=%v", t1d, err)
	}

	// Filtering & ActiveTodoCounts.
	t3, err := createTodo(ctx, s, l.ID, Todo{
		ProjectID: p2.ID,
		Title:     "Benchmark FP8 KV cache",
		Status:    TodoBlocked,
		Priority:  PriorityLow,
		Tags:      []string{"gpu"},
	}, "admin")
	if err != nil || t3.Number != 3 {
		t.Fatalf("create t3: %+v %v", t3, err)
	}

	// Active filter returns t2 (in_progress) before t3 (blocked), excludes done t1.
	active, total, err := s.ListTodos(ctx, TodoFilter{LaneID: l.ID, Status: TodoFilterActive})
	if err != nil || total != 2 || len(active) != 2 || active[0].Number != 2 || active[1].Number != 3 {
		t.Fatalf("active list: total=%d items=%+v err=%v", total, active, err)
	}
	// Tag filter + query filter + unassigned filter.
	byTag, total, err := s.ListTodos(ctx, TodoFilter{LaneID: l.ID, Status: TodoFilterAll, Tag: "GPU"})
	if err != nil || total != 1 || byTag[0].Number != 3 {
		t.Fatalf("tag filter: %+v %d %v", byTag, total, err)
	}
	byQuery, total, err := s.ListTodos(ctx, TodoFilter{LaneID: l.ID, Status: TodoFilterAll, Query: "#1"})
	if err != nil || total != 1 || byQuery[0].Number != 1 {
		t.Fatalf("query #1: %+v %d %v", byQuery, total, err)
	}
	inbox, total, err := s.ListTodos(ctx, TodoFilter{LaneID: l.ID, ProjectID: TodoProjectNone})
	if err != nil || total != 1 || inbox[0].Number != 2 {
		t.Fatalf("inbox filter: %+v %d %v", inbox, total, err)
	}

	byProj, allCounts, err := s.ActiveTodoCounts(ctx, l.ID)
	if err != nil || allCounts.Active != 2 || allCounts.InProgress != 1 || allCounts.Blocked != 1 ||
		byProj[p2.ID].Blocked != 1 || byProj[""].InProgress != 1 {
		t.Fatalf("counts: byProj=%+v all=%+v err=%v", byProj, allCounts, err)
	}

	// Deleting a project unlinks its todos instead of wiping them; deleting a todo never reuses its number.
	if err := s.DeleteProject(ctx, l.ID, p2.ID); err != nil {
		t.Fatal(err)
	}
	t3After, err := s.GetTodo(ctx, l.ID, "3")
	if err != nil || t3After.ProjectID != "" || t3After.ProjectName != "" {
		t.Fatalf("project delete should unlink todo: %+v %v", t3After, err)
	}
	if err := s.DeleteTodo(ctx, l.ID, t3.ID); err != nil {
		t.Fatal(err)
	}
	t4, err := createTodo(ctx, s, l.ID, Todo{Title: "Number never reused"}, "admin")
	if err != nil || t4.Number != 4 {
		t.Fatalf("expected #4 after deleting #3, got %+v %v", t4, err)
	}
}
