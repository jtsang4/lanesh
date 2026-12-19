package files

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jtsang4/lanesh/internal/protocol"
)

// Limits for directory listing and text search.
const (
	DefaultListDepth   = 4
	MaxListDepth       = 16
	MaxListEntries     = 500
	DefaultGrepMatches = 100
	MaxGrepMatches     = 500
	maxGrepFileSize    = 2 << 20
	maxGrepLineRunes   = 240
)

// skipDirs are noise directories skipped during directory listing and search
// (unless explicitly targeted as the root).
var skipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"__pycache__":  true,
	".venv":        true,
}

// IsSkipDir reports whether name is a noise directory skipped during walks.
func IsSkipDir(name string) bool {
	return skipDirs[name]
}

// ListDir walks dir up to maxDepth levels and returns entries relative to dir,
// skipping noise directories and, unless includeHidden is set, dotfiles.
func ListDir(dir string, maxDepth int, includeHidden bool) (protocol.FileListResult, error) {
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return protocol.FileListResult{}, fmt.Errorf("%s: %w", dir, ErrNotFound)
		}
		return protocol.FileListResult{}, err
	}
	if !info.IsDir() {
		return protocol.FileListResult{}, fmt.Errorf("%s is not a directory", dir)
	}
	if maxDepth <= 0 {
		maxDepth = DefaultListDepth
	}
	maxDepth = min(maxDepth, MaxListDepth)

	// Walk the symlink-resolved root so a symlinked directory itself is entered.
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		root = dir
	}

	res := protocol.FileListResult{Path: dir, Entries: []protocol.FileEntry{}}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		name := d.Name()
		if !includeHidden && strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		depth := strings.Count(relSlash, "/") + 1
		if depth > maxDepth {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if len(res.Entries) >= MaxListEntries {
			res.Truncated = true
			return filepath.SkipAll
		}
		entry := protocol.FileEntry{Path: relSlash, Dir: d.IsDir()}
		if d.IsDir() {
			res.Entries = append(res.Entries, entry)
			if skipDirs[name] || depth >= maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if fi, err := d.Info(); err == nil {
			entry.Size = fi.Size()
		}
		res.Entries = append(res.Entries, entry)
		return nil
	})
	return res, nil
}

// GlobFilter matches slash-separated paths against comma-separated positive
// include globs and "!"-prefixed exclude globs.
type GlobFilter struct {
	includes []string
	excludes []string
}

// ParseGlobs splits a comma-separated glob expression into positive includes
// and "!"-prefixed excludes (for example "*.go,!*_test.go,!*vendor*").
func ParseGlobs(raw string) (GlobFilter, error) {
	var f GlobFilter
	if strings.TrimSpace(raw) == "" {
		return f, nil
	}
	for _, part := range strings.Split(raw, ",") {
		pat := strings.TrimSpace(part)
		if pat == "" {
			continue
		}
		neg := false
		if strings.HasPrefix(pat, "!") {
			neg = true
			pat = strings.TrimSpace(pat[1:])
			if pat == "" {
				return f, fmt.Errorf("invalid glob %q: empty exclusion", raw)
			}
		}
		if _, err := path.Match(pat, "x"); err != nil {
			return f, fmt.Errorf("invalid glob %q: %w", pat, err)
		}
		if neg {
			f.excludes = append(f.excludes, pat)
		} else {
			f.includes = append(f.includes, pat)
		}
	}
	return f, nil
}

// MatchDir reports whether a directory should be entered under the exclude globs.
func (f GlobFilter) MatchDir(relSlash string) bool {
	for _, ex := range f.excludes {
		if matchGlob(ex, relSlash) {
			return false
		}
	}
	return true
}

// MatchFile reports whether a file path satisfies the include and exclude globs.
func (f GlobFilter) MatchFile(relSlash string) bool {
	for _, ex := range f.excludes {
		if matchGlob(ex, relSlash) || matchAnySegment(ex, relSlash) {
			return false
		}
	}
	if len(f.includes) == 0 {
		return true
	}
	for _, inc := range f.includes {
		if matchGlob(inc, relSlash) {
			return true
		}
	}
	return false
}

// Grep searches UTF-8 text files under target (a file or directory) for
// p.Pattern, skipping noise directories, binary files and files over 2 MiB.
// When ripgrep (rg) is available on PATH it is used for speed and .gitignore
// awareness, falling back cleanly to a pure-Go walk otherwise.
func Grep(ctx context.Context, target string, p protocol.FileGrepParams) (protocol.FileGrepResult, error) {
	re, globs, limit, err := compileGrep(p)
	if err != nil {
		return protocol.FileGrepResult{}, err
	}
	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return protocol.FileGrepResult{}, fmt.Errorf("%s: %w", target, ErrNotFound)
		}
		return protocol.FileGrepResult{}, err
	}

	// Use ripgrep only for directory walks: for explicitly named single files,
	// ripgrep ignores --max-filesize, binary skipping, and --glob filters.
	if info.IsDir() {
		if rgPath, err := exec.LookPath("rg"); err == nil {
			if res, ok, err := grepRipgrep(ctx, rgPath, target, p, globs, limit); ok {
				return res, err
			}
		}
	}
	return grepGo(ctx, "", target, info, re, globs, limit)
}

// GrepWalk searches UTF-8 text files under start (a file or directory) using
// the pure-Go walker. Match paths and glob filters are evaluated relative to
// root when provided; otherwise directory walks use start and single files use
// their base name.
func GrepWalk(ctx context.Context, root, start string, p protocol.FileGrepParams) (protocol.FileGrepResult, error) {
	re, globs, limit, err := compileGrep(p)
	if err != nil {
		return protocol.FileGrepResult{}, err
	}
	info, err := os.Stat(start)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return protocol.FileGrepResult{}, fmt.Errorf("%s: %w", start, ErrNotFound)
		}
		return protocol.FileGrepResult{}, err
	}
	return grepGo(ctx, root, start, info, re, globs, limit)
}

func compileGrep(p protocol.FileGrepParams) (*regexp.Regexp, GlobFilter, int, error) {
	if p.Pattern == "" {
		return nil, GlobFilter{}, 0, errors.New("pattern is empty")
	}
	expr := p.Pattern
	if !p.Regex {
		expr = regexp.QuoteMeta(expr)
	}
	if p.IgnoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, GlobFilter{}, 0, fmt.Errorf("invalid pattern: %w", err)
	}
	globs, err := ParseGlobs(p.Glob)
	if err != nil {
		return nil, GlobFilter{}, 0, err
	}
	limit := p.MaxMatches
	if limit <= 0 {
		limit = DefaultGrepMatches
	}
	return re, globs, min(limit, MaxGrepMatches), nil
}

func grepRipgrep(ctx context.Context, rgPath, target string, p protocol.FileGrepParams, globs GlobFilter, limit int) (protocol.FileGrepResult, bool, error) {
	rgCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	args := []string{
		"--no-config",
		"--json",
		"--crlf",
		"--no-messages",
		"--hidden",
		"--no-ignore-parent",
		"--max-filesize", "2M",
	}
	if !p.Regex {
		args = append(args, "-F")
	}
	if p.IgnoreCase {
		args = append(args, "-i")
	} else {
		args = append(args, "-s")
	}
	// Ripgrep evaluates --glob in order (last match wins), so positive includes
	// must precede skipDirs and explicit excludes.
	for _, inc := range globs.includes {
		args = append(args, "--glob", inc)
	}
	skipList := make([]string, 0, len(skipDirs))
	for dir := range skipDirs {
		skipList = append(skipList, dir)
	}
	sort.Strings(skipList)
	for _, dir := range skipList {
		args = append(args, "--glob", "!"+dir)
	}
	for _, ex := range globs.excludes {
		args = append(args, "--glob", "!"+ex)
	}

	root, err := filepath.EvalSymlinks(target)
	if err != nil {
		root = target
	}
	args = append(args, "--", p.Pattern, ".")

	cmd := exec.CommandContext(rgCtx, rgPath, args...) //nolint:gosec // Pattern and target are passed after "--".
	cmd.Dir = root
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return protocol.FileGrepResult{}, false, nil
	}
	if err := cmd.Start(); err != nil {
		return protocol.FileGrepResult{}, false, nil
	}

	res := protocol.FileGrepResult{Path: target, Matches: []protocol.GrepMatch{}}
	seenFiles := map[string]bool{}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 4<<20)

	type rgText struct {
		Text  string `json:"text"`
		Bytes string `json:"bytes"`
	}
	type rgMsg struct {
		Type string `json:"type"`
		Data struct {
			Path       rgText `json:"path"`
			Lines      rgText `json:"lines"`
			LineNumber int    `json:"line_number"`
			Stats      struct {
				Searches int `json:"searches"`
			} `json:"stats"`
		} `json:"data"`
	}

	stoppedEarly := false
	for sc.Scan() {
		var msg rgMsg
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		switch msg.Type {
		case "match":
			// Skip non-UTF8 paths or lines (ripgrep encodes them as base64 in
			// "bytes" instead of "text") to preserve parity with grepGo.
			if msg.Data.Path.Bytes != "" || msg.Data.Lines.Bytes != "" {
				continue
			}
			if len(res.Matches) >= limit {
				res.Truncated = true
				stoppedEarly = true
				cancel()
				break
			}
			rel := filepath.ToSlash(msg.Data.Path.Text)
			rel = strings.TrimPrefix(rel, "./")
			if !seenFiles[rel] {
				seenFiles[rel] = true
				res.FilesMatched++
			}
			line := strings.TrimRight(msg.Data.Lines.Text, "\r\n")
			res.Matches = append(res.Matches, protocol.GrepMatch{
				Path: rel,
				Line: msg.Data.LineNumber,
				Text: clipRunes(line, maxGrepLineRunes),
			})
		case "summary":
			if msg.Data.Stats.Searches > res.FilesSearched {
				res.FilesSearched = msg.Data.Stats.Searches
			}
		}
		if stoppedEarly {
			break
		}
	}
	scanErr := sc.Err()
	if scanErr != nil && !stoppedEarly {
		// Kill rg before Wait so a huge JSON line (bufio.ErrTooLong) cannot
		// deadlock on an unread stdout pipe, then fall back cleanly to grepGo.
		cancel()
		_ = cmd.Wait()
		if ctx.Err() != nil {
			return protocol.FileGrepResult{}, true, ctx.Err()
		}
		return protocol.FileGrepResult{}, false, nil
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return protocol.FileGrepResult{}, true, ctx.Err()
	}
	if stoppedEarly {
		if res.FilesSearched < res.FilesMatched {
			res.FilesSearched = res.FilesMatched
		}
		return res, true, nil
	}
	if waitErr != nil {
		var ee *exec.ExitError
		// Exit code 1 means "no matches" in ripgrep; exit code 2 with zero
		// matches (e.g. a Go-only regex feature) falls back to pure-Go grep.
		if errors.As(waitErr, &ee) && ee.ExitCode() == 1 {
			return res, true, nil
		}
		if len(res.Matches) == 0 && res.FilesSearched == 0 {
			return protocol.FileGrepResult{}, false, nil
		}
	}
	if res.FilesSearched < res.FilesMatched {
		res.FilesSearched = res.FilesMatched
	}
	return res, true, nil
}

func grepGo(ctx context.Context, root, target string, info fs.FileInfo, re *regexp.Regexp, globs GlobFilter, limit int) (protocol.FileGrepResult, error) {
	res := protocol.FileGrepResult{Path: target, Matches: []protocol.GrepMatch{}}
	grepOne := func(fullPath, displayPath string, size int64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !globs.MatchFile(displayPath) {
			return nil
		}
		if size > maxGrepFileSize {
			res.Skipped = append(res.Skipped, displayPath+" (larger than 2 MB)")
			return nil
		}
		data, err := os.ReadFile(fullPath) //nolint:gosec // Callers validate target against policy.
		if err != nil {
			return nil
		}
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			return nil
		}
		res.FilesSearched++
		matched := false
		sc := bufio.NewScanner(bytes.NewReader(data))
		// Allow a single line occupying the full maxGrepFileSize file.
		sc.Buffer(make([]byte, 64<<10), maxGrepFileSize+1)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			if !re.MatchString(line) {
				continue
			}
			if len(res.Matches) >= limit {
				res.Truncated = true
				return filepath.SkipAll
			}
			if !matched {
				matched = true
				res.FilesMatched++
			}
			res.Matches = append(res.Matches, protocol.GrepMatch{
				Path: displayPath, Line: n, Text: clipRunes(strings.TrimRight(line, "\r"), maxGrepLineRunes),
			})
		}
		if err := sc.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				res.Skipped = append(res.Skipped, displayPath+" (line too long)")
				return nil
			}
			return err
		}
		return nil
	}

	if !info.IsDir() {
		displayPath := filepath.Base(target)
		if root != "" {
			matchRoot := root
			if rr, err := filepath.EvalSymlinks(root); err == nil {
				matchRoot = rr
			}
			absTarget := target
			if rt, err := filepath.EvalSymlinks(target); err == nil {
				absTarget = rt
			}
			if rel, err := filepath.Rel(matchRoot, absTarget); err == nil && filepath.IsLocal(rel) {
				displayPath = filepath.ToSlash(rel)
			}
		}
		if err := grepOne(target, displayPath, info.Size()); err != nil && !errors.Is(err, filepath.SkipAll) {
			return protocol.FileGrepResult{}, err
		}
		return res, nil
	}

	walkStart, err := filepath.EvalSymlinks(target)
	if err != nil {
		walkStart = target
	}
	matchRoot := walkStart
	if root != "" {
		if rr, err := filepath.EvalSymlinks(root); err == nil {
			matchRoot = rr
		} else {
			matchRoot = root
		}
	}
	walkErr := filepath.WalkDir(walkStart, func(path string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(matchRoot, path)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			if path != walkStart && (skipDirs[d.Name()] || !globs.MatchDir(relSlash)) {
				return filepath.SkipDir
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		return grepOne(path, relSlash, fi.Size())
	})
	if walkErr != nil && !errors.Is(walkErr, filepath.SkipAll) {
		return protocol.FileGrepResult{}, walkErr
	}
	return res, nil
}

func matchGlob(pattern, relSlash string) bool {
	if ok, _ := path.Match(pattern, path.Base(relSlash)); ok {
		return true
	}
	ok, _ := path.Match(pattern, relSlash)
	return ok
}

func matchAnySegment(pattern, relSlash string) bool {
	for _, seg := range strings.Split(relSlash, "/") {
		if ok, _ := path.Match(pattern, seg); ok {
			return true
		}
	}
	return false
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
