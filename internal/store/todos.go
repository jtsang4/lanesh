package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jtsang4/lanesh/internal/auth"
)

// Todo limits.
const (
	MaxTodoTitle     = 160
	MaxTodoBody      = 40 << 10 // bytes; same ceiling as project context (accommodates CJK UTF-8)
	MaxTodoNote      = 12 << 10 // bytes per progress note
	MaxTodoTags      = 10
	MaxTodoTagLen    = 32
	TodoHistoryLimit = 10
)

// Todo statuses.
const (
	TodoOpen       = "open"
	TodoInProgress = "in_progress"
	TodoBlocked    = "blocked"
	TodoDone       = "done"
	TodoCanceled   = "canceled"

	// Virtual filter groupings used by TodoFilter.Status.
	TodoFilterActive = "active"
	TodoFilterClosed = "closed"
	TodoFilterAll    = "all"
)

// Todo priorities.
const (
	PriorityHigh   = "high"
	PriorityNormal = "normal"
	PriorityLow    = "low"
)

// TodoProjectNone selects todos that are not linked to any project (lane inbox).
const TodoProjectNone = "__none__"

// ErrTodoStale is returned when a todo changed after the revision an update was
// based on.
var ErrTodoStale = errors.New("the todo changed since that revision")

// ValidTodoStatus reports whether s is a concrete todo status.
func ValidTodoStatus(s string) bool {
	switch s {
	case TodoOpen, TodoInProgress, TodoBlocked, TodoDone, TodoCanceled:
		return true
	default:
		return false
	}
}

// IsActiveTodoStatus reports whether s is an unfinished status.
func IsActiveTodoStatus(s string) bool {
	return s == TodoOpen || s == TodoInProgress || s == TodoBlocked
}

// ValidTodoPriority reports whether p is a valid priority level.
func ValidTodoPriority(p string) bool {
	switch p {
	case PriorityHigh, PriorityNormal, PriorityLow:
		return true
	default:
		return false
	}
}

// Todo is a numbered work item inside a lane, optionally belonging to a project.
type Todo struct {
	ID             string     `json:"id"`
	LaneID         string     `json:"lane_id"`
	Number         int        `json:"number"`
	ProjectID      string     `json:"project_id,omitempty"`
	ProjectName    string     `json:"project_name,omitempty"`
	Title          string     `json:"title"`
	Body           string     `json:"body"`
	Status         string     `json:"status"`
	Priority       string     `json:"priority"`
	Tags           []string   `json:"tags"`
	Revision       int        `json:"revision"`
	ClaimedBy      string     `json:"claimed_by,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	CompletedAt    *time.Time `json:"completed_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	CreatedBy      string     `json:"created_by"`
	UpdatedAt      time.Time  `json:"updated_at"`
	UpdatedBy      string     `json:"updated_by"`
	ChecklistDone  int        `json:"checklist_done"`
	ChecklistTotal int        `json:"checklist_total"`
	NoteCount      int        `json:"note_count"`
}

// TodoRevision is a title/body snapshot of a todo after one edit.
type TodoRevision struct {
	Revision  int       `json:"revision"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
}

// TodoNote is an append-only progress, handoff, or completion note on a todo.
type TodoNote struct {
	ID        string    `json:"id"`
	TodoID    string    `json:"todo_id"`
	Body      string    `json:"body"`
	Actor     string    `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
}

// TodoCounts aggregates active todo counts for a project or lane.
type TodoCounts struct {
	Active     int `json:"active"`
	Open       int `json:"open"`
	InProgress int `json:"in_progress"`
	Blocked    int `json:"blocked"`
}

// Summary returns the first non-heading content line of the todo's body,
// useful for compact list previews.
func (t Todo) Summary() string {
	for _, raw := range strings.Split(t.Body, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "---") {
			continue
		}
		line = strings.TrimLeft(line, "-*+ ")
		if strings.HasPrefix(line, "[ ] ") || strings.HasPrefix(line, "[x] ") || strings.HasPrefix(line, "[X] ") {
			line = strings.TrimSpace(line[4:])
		}
		if line != "" {
			return line
		}
	}
	return ""
}

// ChecklistProgress counts GFM task list items (- [ ] / - [x]) in Markdown,
// ignoring fenced code blocks.
func ChecklistProgress(body string) (done, total int) {
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	for _, raw := range strings.Split(body, "\n") {
		trimmed := strings.TrimLeft(raw, " \t")
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = n
				continue
			}
			if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				inFence = false
				continue
			}
		}
		if inFence {
			continue
		}
		if len(trimmed) < 6 {
			continue
		}
		if trimmed[0] != '-' && trimmed[0] != '*' && trimmed[0] != '+' {
			continue
		}
		rest := strings.TrimLeft(trimmed[1:], " \t")
		if len(rest) < 4 || rest[0] != '[' || rest[2] != ']' || (rest[3] != ' ' && rest[3] != '\t') {
			continue
		}
		switch rest[1] {
		case ' ':
			total++
		case 'x', 'X':
			total++
			done++
		}
	}
	return done, total
}

// Validate checks and normalizes a todo's fields.
func (t *Todo) Validate() error {
	t.Title = strings.TrimSpace(t.Title)
	switch {
	case t.Title == "":
		return errors.New("todo title is empty")
	case utf8.RuneCountInString(t.Title) > MaxTodoTitle:
		return fmt.Errorf("todo title is longer than %d characters", MaxTodoTitle)
	case strings.IndexFunc(t.Title, unicode.IsControl) >= 0:
		return errors.New("todo title contains control characters")
	case len(t.Body) > MaxTodoBody:
		return fmt.Errorf("todo body is %d bytes; the limit is %d", len(t.Body), MaxTodoBody)
	}
	if t.Status == "" {
		t.Status = TodoOpen
	}
	if !ValidTodoStatus(t.Status) {
		return fmt.Errorf("unknown status %q (expected open, in_progress, blocked, done, or canceled)", t.Status)
	}
	if t.Priority == "" {
		t.Priority = PriorityNormal
	}
	if !ValidTodoPriority(t.Priority) {
		return fmt.Errorf("unknown priority %q (expected high, normal, or low)", t.Priority)
	}
	tags, err := NormalizeTags(t.Tags)
	if err != nil {
		return err
	}
	t.Tags = tags
	t.ChecklistDone, t.ChecklistTotal = ChecklistProgress(t.Body)
	return nil
}

// NormalizeTags validates, lowercases, trims, and deduplicates todo tags.
func NormalizeTags(in []string) ([]string, error) {
	if len(in) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		tag := strings.ToLower(strings.TrimSpace(raw))
		tag = strings.TrimPrefix(tag, "#")
		if tag == "" {
			continue
		}
		if utf8.RuneCountInString(tag) > MaxTodoTagLen {
			return nil, fmt.Errorf("tag %q is longer than %d characters", tag, MaxTodoTagLen)
		}
		if strings.IndexFunc(tag, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
			return nil, fmt.Errorf("tag %q must not contain spaces or control characters", tag)
		}
		if !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}
	if len(out) > MaxTodoTags {
		return nil, fmt.Errorf("a todo has at most %d tags", MaxTodoTags)
	}
	return out, nil
}

func validateNoteBody(body string) (string, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return "", errors.New("note body is empty")
	}
	if len(body) > MaxTodoNote {
		return "", fmt.Errorf("note is %d bytes; the limit is %d", len(body), MaxTodoNote)
	}
	return body, nil
}

func encodeTags(tags []string) string {
	if tags == nil {
		tags = []string{}
	}
	b, _ := json.Marshal(tags)
	return string(b)
}

func nullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

const todoSelect = `
	t.id, t.lane_id, t.number, COALESCE(t.project_id, ''), COALESCE(p.name, ''),
	t.title, t.body, t.status, t.priority, t.tags, t.revision,
	t.claimed_by, t.started_at, t.completed_at,
	t.created_at, t.created_by, t.updated_at, t.updated_by,
	(SELECT COUNT(*) FROM todo_notes n WHERE n.todo_id = t.id)`

func scanTodo(row interface{ Scan(...any) error }) (Todo, error) {
	var td Todo
	var tagsJSON string
	var started, completed sql.NullInt64
	var created, updated int64
	if err := row.Scan(
		&td.ID, &td.LaneID, &td.Number, &td.ProjectID, &td.ProjectName,
		&td.Title, &td.Body, &td.Status, &td.Priority, &tagsJSON, &td.Revision,
		&td.ClaimedBy, &started, &completed,
		&created, &td.CreatedBy, &updated, &td.UpdatedBy,
		&td.NoteCount,
	); err != nil {
		return td, err
	}
	td.StartedAt = nullTime(started)
	td.CompletedAt = nullTime(completed)
	td.CreatedAt = time.Unix(created, 0)
	td.UpdatedAt = time.Unix(updated, 0)
	if err := json.Unmarshal([]byte(tagsJSON), &td.Tags); err != nil || td.Tags == nil {
		td.Tags = []string{}
	}
	td.ChecklistDone, td.ChecklistTotal = ChecklistProgress(td.Body)
	return td, nil
}

// ParseTodoNumber parses a todo reference like "12" or "#12" into a positive number.
func ParseTodoNumber(ref string) (int, bool) {
	ref = strings.TrimSpace(ref)
	ref = strings.TrimPrefix(ref, "#")
	if ref == "" {
		return 0, false
	}
	n, err := strconv.Atoi(ref)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func getTodo(ctx context.Context, q queryer, laneID, ref string) (Todo, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Todo{}, ErrNotFound
	}
	var row *sql.Row
	if num, ok := ParseTodoNumber(ref); ok {
		row = q.QueryRowContext(ctx, "SELECT "+todoSelect+
			" FROM todos t LEFT JOIN projects p ON p.id = t.project_id WHERE t.lane_id = ? AND t.number = ?",
			laneID, num)
	} else {
		row = q.QueryRowContext(ctx, "SELECT "+todoSelect+
			" FROM todos t LEFT JOIN projects p ON p.id = t.project_id WHERE t.lane_id = ? AND t.id = ?",
			laneID, ref)
	}
	td, err := scanTodo(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Todo{}, ErrNotFound
	}
	return td, err
}

// GetTodo returns a todo of a lane by number (e.g. "12" or "#12") or by ID.
func (s *Store) GetTodo(ctx context.Context, laneID, ref string) (Todo, error) {
	return getTodo(ctx, s.db, laneID, ref)
}

// CreateTodo creates a numbered todo at revision 1 and saves its initial snapshot.
func (s *Store) CreateTodo(ctx context.Context, laneID string, td Todo, actor string) (Todo, error) {
	created, _, err := s.CreateTodoWithNote(ctx, laneID, td, actor, "")
	return created, err
}

// CreateTodoWithNote creates a numbered todo at revision 1 and, when noteBody
// is non-empty, appends the initial note in the same transaction so note
// validation errors never leave an orphan todo behind.
func (s *Store) CreateTodoWithNote(ctx context.Context, laneID string, td Todo, actor, noteBody string) (Todo, *TodoNote, error) {
	var cleanNote string
	if strings.TrimSpace(noteBody) != "" {
		var err error
		cleanNote, err = validateNoteBody(noteBody)
		if err != nil {
			return Todo{}, nil, err
		}
	}
	if err := td.Validate(); err != nil {
		return Todo{}, nil, err
	}
	now := time.Unix(s.unix(), 0)
	td.ID = auth.NewID("tdo_")
	td.LaneID = laneID
	td.Revision = 1
	td.CreatedAt = now
	td.CreatedBy = actor
	td.UpdatedAt = now
	td.UpdatedBy = actor
	switch td.Status {
	case TodoInProgress:
		td.ClaimedBy = actor
		t := now
		td.StartedAt = &t
		td.CompletedAt = nil
	case TodoDone, TodoCanceled:
		td.ClaimedBy = ""
		t := now
		td.CompletedAt = &t
	default:
		td.ClaimedBy = ""
		td.StartedAt = nil
		td.CompletedAt = nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Todo{}, nil, err
	}
	defer tx.Rollback() //nolint:errcheck // No-op after commit.

	if td.ProjectID != "" {
		var pname string
		err := tx.QueryRowContext(ctx, "SELECT name FROM projects WHERE id = ? AND lane_id = ?", td.ProjectID, laneID).Scan(&pname)
		if errors.Is(err, sql.ErrNoRows) {
			return Todo{}, nil, fmt.Errorf("project not found: %w", ErrNotFound)
		}
		if err != nil {
			return Todo{}, nil, err
		}
		td.ProjectName = pname
	}

	var num int
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO lane_todo_seq (lane_id, next_number) VALUES (?, 2)
		ON CONFLICT(lane_id) DO UPDATE SET next_number = next_number + 1
		RETURNING next_number - 1`, laneID).Scan(&num); err != nil {
		return Todo{}, nil, err
	}
	td.Number = num

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO todos (
			id, lane_id, number, project_id, title, body, status, priority, tags,
			revision, claimed_by, started_at, completed_at,
			created_at, created_by, updated_at, updated_by
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		td.ID, td.LaneID, td.Number, nullString(td.ProjectID), td.Title, td.Body,
		td.Status, td.Priority, encodeTags(td.Tags),
		td.Revision, td.ClaimedBy, nullUnix(td.StartedAt), nullUnix(td.CompletedAt),
		td.CreatedAt.Unix(), td.CreatedBy, td.UpdatedAt.Unix(), td.UpdatedBy,
	); err != nil {
		return Todo{}, nil, err
	}
	if err := saveTodoRevision(ctx, tx, td); err != nil {
		return Todo{}, nil, err
	}

	var addedNote *TodoNote
	if cleanNote != "" {
		n := TodoNote{
			ID:        auth.NewID("tdn_"),
			TodoID:    td.ID,
			Body:      cleanNote,
			Actor:     actor,
			CreatedAt: now,
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO todo_notes (id, todo_id, body, actor, created_at) VALUES (?, ?, ?, ?, ?)",
			n.ID, n.TodoID, n.Body, n.Actor, n.CreatedAt.Unix()); err != nil {
			return Todo{}, nil, err
		}
		addedNote = &n
		td.NoteCount = 1
	}
	if err := tx.Commit(); err != nil {
		return Todo{}, nil, err
	}
	return td, addedNote, nil
}

// UpdateTodo applies change to a todo and optionally appends noteBody in the
// same transaction. With base > 0 the update fails with ErrTodoStale unless the
// todo is still at revision base. Appending only a note does not bump revision
// (so concurrent body edits do not conflict with progress notes) but refreshes
// updated_at and updated_by.
//
// change runs inside the transaction, which holds the store's only connection:
// it must not use the store (look up what it needs beforehand).
func (s *Store) UpdateTodo(ctx context.Context, laneID, ref string, base int, actor, noteBody string, change func(*Todo) error) (Todo, *TodoNote, error) {
	var cleanNote string
	if strings.TrimSpace(noteBody) != "" {
		var err error
		cleanNote, err = validateNoteBody(noteBody)
		if err != nil {
			return Todo{}, nil, err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Todo{}, nil, err
	}
	defer tx.Rollback() //nolint:errcheck // No-op after commit.

	cur, err := getTodo(ctx, tx, laneID, ref)
	if err != nil {
		return Todo{}, nil, err
	}
	if base > 0 && base != cur.Revision {
		return cur, nil, fmt.Errorf("%w (%d; it is now at %d)", ErrTodoStale, base, cur.Revision)
	}

	next := cur
	next.Tags = append([]string(nil), cur.Tags...)
	if change != nil {
		if err := change(&next); err != nil {
			return cur, nil, err
		}
	}
	if err := next.Validate(); err != nil {
		return cur, nil, err
	}

	if next.ProjectID != cur.ProjectID {
		if next.ProjectID == "" {
			next.ProjectName = ""
		} else {
			var pname string
			err := tx.QueryRowContext(ctx, "SELECT name FROM projects WHERE id = ? AND lane_id = ?", next.ProjectID, laneID).Scan(&pname)
			if errors.Is(err, sql.ErrNoRows) {
				return cur, nil, fmt.Errorf("project not found: %w", ErrNotFound)
			}
			if err != nil {
				return cur, nil, err
			}
			next.ProjectName = pname
		}
	}

	fieldsChanged := next.ProjectID != cur.ProjectID ||
		next.Title != cur.Title ||
		next.Body != cur.Body ||
		next.Status != cur.Status ||
		next.Priority != cur.Priority ||
		encodeTags(next.Tags) != encodeTags(cur.Tags)

	if !fieldsChanged && cleanNote == "" {
		return cur, nil, nil
	}

	now := time.Unix(s.unix(), 0)
	next.UpdatedAt = now
	next.UpdatedBy = actor

	if fieldsChanged {
		next.Revision = cur.Revision + 1
		if next.Status != cur.Status {
			switch next.Status {
			case TodoInProgress:
				next.ClaimedBy = actor
				t := now
				next.StartedAt = &t
				next.CompletedAt = nil
			case TodoDone, TodoCanceled:
				next.ClaimedBy = ""
				if next.CompletedAt == nil {
					t := now
					next.CompletedAt = &t
				}
			default: // open or blocked
				next.ClaimedBy = ""
				next.CompletedAt = nil
			}
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE todos SET
				project_id = ?, title = ?, body = ?, status = ?, priority = ?, tags = ?,
				revision = ?, claimed_by = ?, started_at = ?, completed_at = ?,
				updated_at = ?, updated_by = ?
			WHERE id = ?`,
			nullString(next.ProjectID), next.Title, next.Body, next.Status, next.Priority, encodeTags(next.Tags),
			next.Revision, next.ClaimedBy, nullUnix(next.StartedAt), nullUnix(next.CompletedAt),
			next.UpdatedAt.Unix(), next.UpdatedBy, cur.ID,
		); err != nil {
			return cur, nil, err
		}
		if next.Title != cur.Title || next.Body != cur.Body {
			if err := saveTodoRevision(ctx, tx, next); err != nil {
				return cur, nil, err
			}
		}
	} else {
		if _, err := tx.ExecContext(ctx, "UPDATE todos SET updated_at = ?, updated_by = ? WHERE id = ?",
			next.UpdatedAt.Unix(), next.UpdatedBy, cur.ID); err != nil {
			return cur, nil, err
		}
	}

	var addedNote *TodoNote
	if cleanNote != "" {
		n := TodoNote{
			ID:        auth.NewID("tdn_"),
			TodoID:    cur.ID,
			Body:      cleanNote,
			Actor:     actor,
			CreatedAt: now,
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO todo_notes (id, todo_id, body, actor, created_at) VALUES (?, ?, ?, ?, ?)",
			n.ID, n.TodoID, n.Body, n.Actor, n.CreatedAt.Unix()); err != nil {
			return cur, nil, err
		}
		next.NoteCount = cur.NoteCount + 1
		addedNote = &n
	}

	return next, addedNote, tx.Commit()
}

func saveTodoRevision(ctx context.Context, tx *sql.Tx, td Todo) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO todo_revisions (todo_id, revision, title, body, updated_at, updated_by)
		VALUES (?, ?, ?, ?, ?, ?)`,
		td.ID, td.Revision, td.Title, td.Body, td.UpdatedAt.Unix(), td.UpdatedBy); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		DELETE FROM todo_revisions
		WHERE todo_id = ? AND revision NOT IN (
			SELECT revision FROM todo_revisions WHERE todo_id = ? ORDER BY revision DESC LIMIT ?
		)`, td.ID, td.ID, TodoHistoryLimit)
	return err
}

// TodoRevisions returns the kept title/body snapshots of a todo, newest first.
func (s *Store) TodoRevisions(ctx context.Context, todoID string) ([]TodoRevision, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT revision, title, body, updated_at, updated_by
		FROM todo_revisions WHERE todo_id = ? ORDER BY revision DESC`, todoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TodoRevision{}
	for rows.Next() {
		var r TodoRevision
		var updated int64
		if err := rows.Scan(&r.Revision, &r.Title, &r.Body, &updated, &r.UpdatedBy); err != nil {
			return nil, err
		}
		r.UpdatedAt = time.Unix(updated, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

// AddTodoNote appends a progress note to a todo without bumping its revision.
func (s *Store) AddTodoNote(ctx context.Context, laneID, ref, body, actor string) (Todo, TodoNote, error) {
	td, note, err := s.UpdateTodo(ctx, laneID, ref, 0, actor, body, nil)
	if err != nil {
		return Todo{}, TodoNote{}, err
	}
	if note == nil {
		return Todo{}, TodoNote{}, errors.New("note body is empty")
	}
	return td, *note, nil
}

// ListTodoNotes returns a todo's notes in chronological order (oldest first).
func (s *Store) ListTodoNotes(ctx context.Context, todoID string) ([]TodoNote, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, todo_id, body, actor, created_at
		FROM todo_notes WHERE todo_id = ? ORDER BY created_at ASC, rowid ASC`, todoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TodoNote{}
	for rows.Next() {
		var n TodoNote
		var created int64
		if err := rows.Scan(&n.ID, &n.TodoID, &n.Body, &n.Actor, &created); err != nil {
			return nil, err
		}
		n.CreatedAt = time.Unix(created, 0)
		out = append(out, n)
	}
	return out, rows.Err()
}

// DeleteTodoNote removes a single note from a todo.
func (s *Store) DeleteTodoNote(ctx context.Context, todoID, noteID string) error {
	return expectOne(s.db.ExecContext(ctx, "DELETE FROM todo_notes WHERE id = ? AND todo_id = ?", noteID, todoID))
}

// DeleteTodo permanently removes a todo along with its revisions and notes.
func (s *Store) DeleteTodo(ctx context.Context, laneID, id string) error {
	return expectOne(s.db.ExecContext(ctx, "DELETE FROM todos WHERE id = ? AND lane_id = ?", id, laneID))
}

// TodoFilter selects a page of a lane's todos.
type TodoFilter struct {
	LaneID    string
	ProjectID string // specific project ID, TodoProjectNone for unassigned, or "" for any
	Status    string // "", "active", "closed", "all", or a concrete status
	Priority  string // optional priority filter
	Tag       string // optional single tag filter (case-insensitive)
	Query     string // optional case-insensitive substring search in title/body/tags/number
	Sort      string // "", "default", "updated", "newest"
	Limit     int    // <= 0 returns all (use LimitOnlyCount for count-only queries)
	Offset    int
	CountOnly bool
}

// ListTodos returns matching todos together with the total number of matches.
func (s *Store) ListTodos(ctx context.Context, f TodoFilter) ([]Todo, int, error) {
	where := " WHERE t.lane_id = ?"
	args := []any{f.LaneID}

	switch f.ProjectID {
	case "":
	case TodoProjectNone:
		where += " AND t.project_id IS NULL"
	default:
		where += " AND t.project_id = ?"
		args = append(args, f.ProjectID)
	}

	status := strings.TrimSpace(strings.ToLower(f.Status))
	switch status {
	case "", TodoFilterActive:
		where += " AND t.status IN ('open', 'in_progress', 'blocked')"
	case TodoFilterClosed:
		where += " AND t.status IN ('done', 'canceled')"
	case TodoFilterAll:
	default:
		if !ValidTodoStatus(status) {
			return nil, 0, fmt.Errorf("unknown status filter %q", f.Status)
		}
		where += " AND t.status = ?"
		args = append(args, status)
	}

	if p := strings.TrimSpace(strings.ToLower(f.Priority)); p != "" {
		if !ValidTodoPriority(p) {
			return nil, 0, fmt.Errorf("unknown priority filter %q", f.Priority)
		}
		where += " AND t.priority = ?"
		args = append(args, p)
	}

	if tag := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(f.Tag)), "#"); tag != "" {
		where += " AND EXISTS (SELECT 1 FROM json_each(t.tags) WHERE value = ?)"
		args = append(args, tag)
	}

	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + escapeLike(strings.ToLower(q)) + "%"
		if num, ok := ParseTodoNumber(q); ok {
			where += " AND (t.number = ? OR lower(t.title) LIKE ? ESCAPE '\\' OR lower(t.body) LIKE ? ESCAPE '\\' OR lower(t.tags) LIKE ? ESCAPE '\\')"
			args = append(args, num, like, like, like)
		} else {
			where += " AND (lower(t.title) LIKE ? ESCAPE '\\' OR lower(t.body) LIKE ? ESCAPE '\\' OR lower(t.tags) LIKE ? ESCAPE '\\')"
			args = append(args, like, like, like)
		}
	}

	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM todos t"+where, args...).Scan(&total); err != nil { //nolint:gosec // where is built from constant clauses.
		return nil, 0, err
	}
	if f.CountOnly {
		return []Todo{}, total, nil
	}

	var orderBy string
	switch strings.ToLower(strings.TrimSpace(f.Sort)) {
	case "updated":
		orderBy = " ORDER BY t.updated_at DESC, t.number DESC"
	case "newest":
		orderBy = " ORDER BY t.number DESC"
	default:
		if status == TodoDone || status == TodoCanceled || status == TodoFilterClosed {
			orderBy = " ORDER BY COALESCE(t.completed_at, t.updated_at) DESC, t.number DESC"
		} else {
			orderBy = ` ORDER BY
				CASE t.status
					WHEN 'in_progress' THEN 0
					WHEN 'blocked' THEN 1
					WHEN 'open' THEN 2
					WHEN 'done' THEN 3
					WHEN 'canceled' THEN 4
					ELSE 5
				END,
				CASE t.priority
					WHEN 'high' THEN 0
					WHEN 'normal' THEN 1
					WHEN 'low' THEN 2
					ELSE 3
				END,
				t.updated_at DESC, t.number DESC`
		}
	}

	q := "SELECT " + todoSelect + " FROM todos t LEFT JOIN projects p ON p.id = t.project_id" + where + orderBy //nolint:gosec // query clauses are constants.
	if f.Limit > 0 {
		q += " LIMIT ? OFFSET ?"
		args = append(args, f.Limit, max(f.Offset, 0))
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Todo{}
	for rows.Next() {
		td, err := scanTodo(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, td)
	}
	return out, total, rows.Err()
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// ActiveTodoCounts returns active todo counts grouped by project ID (empty key
// for unassigned lane-inbox todos) and the overall lane totals.
func (s *Store) ActiveTodoCounts(ctx context.Context, laneID string) (map[string]TodoCounts, TodoCounts, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(project_id, ''), status, COUNT(*)
		FROM todos
		WHERE lane_id = ? AND status IN ('open', 'in_progress', 'blocked')
		GROUP BY COALESCE(project_id, ''), status`, laneID)
	if err != nil {
		return nil, TodoCounts{}, err
	}
	defer rows.Close()
	byProject := map[string]TodoCounts{}
	var all TodoCounts
	for rows.Next() {
		var pid, status string
		var n int
		if err := rows.Scan(&pid, &status, &n); err != nil {
			return nil, TodoCounts{}, err
		}
		c := byProject[pid]
		c.Active += n
		all.Active += n
		switch status {
		case TodoOpen:
			c.Open += n
			all.Open += n
		case TodoInProgress:
			c.InProgress += n
			all.InProgress += n
		case TodoBlocked:
			c.Blocked += n
			all.Blocked += n
		}
		byProject[pid] = c
	}
	return byProject, all, rows.Err()
}
