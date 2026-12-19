package skills

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtsang4/lanesh/internal/protocol"
)

func TestGrep(t *testing.T) {
	home := t.TempDir()
	srcs := DefaultSources(home)
	writeSkill(t, srcs[0].Dir, "g", "---\nname: g\n---", map[string]string{
		"references/api.md":   "Intro\nCall the API with --token\nnothing here\n",
		"references/guide.md": "Use the api wisely\n",
		"scripts/run.sh":      "echo token\n",
		"bin.dat":             "token\x00binary",
		"node_modules/x.js":   "token",
		"long.txt":            strings.Repeat("x", 300) + " token",
	})
	idx := Scan(srcs)

	ctx := context.Background()
	res, err := Grep(ctx, idx, protocol.SkillGrepParams{Skill: "g", Pattern: "token", IgnoreCase: true})
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]int{}
	for _, m := range res.Matches {
		paths[m.Path] = m.Line
	}
	if len(res.Matches) != 3 || paths["references/api.md"] != 2 || paths["scripts/run.sh"] != 1 || paths["long.txt"] != 1 {
		t.Fatalf("matches = %+v", res.Matches)
	}
	for _, m := range res.Matches {
		if m.Path == "long.txt" && (!strings.HasSuffix(m.Text, "…") || len([]rune(m.Text)) != 241) {
			t.Fatalf("long lines must be clipped: %q", m.Text)
		}
	}
	if res.FilesMatched != 3 {
		t.Fatalf("files matched = %d", res.FilesMatched)
	}

	// Case, path scope, single-file path scope, regex, limits, and cancellation.
	if res, _ := Grep(ctx, idx, protocol.SkillGrepParams{Skill: "g", Pattern: "API", Path: "references/"}); len(res.Matches) != 1 || res.Matches[0].Path != "references/api.md" {
		t.Fatalf("case-sensitive scoped: %+v", res.Matches)
	}
	if res, _ := Grep(ctx, idx, protocol.SkillGrepParams{Skill: "g", Pattern: "API", Path: "references/api.md"}); len(res.Matches) != 1 || res.Matches[0].Path != "references/api.md" {
		t.Fatalf("single-file scoped: %+v", res.Matches)
	}
	if res, _ := Grep(ctx, idx, protocol.SkillGrepParams{Skill: "g", Pattern: `^(Intro|Use)\b`, Regex: true}); len(res.Matches) != 2 {
		t.Fatalf("regex: %+v", res.Matches)
	}
	if res, _ := Grep(ctx, idx, protocol.SkillGrepParams{Skill: "g", Pattern: "e", MaxMatches: 2}); len(res.Matches) != 2 || !res.Truncated {
		t.Fatalf("limit: %d truncated=%v", len(res.Matches), res.Truncated)
	}
	if res, _ := Grep(ctx, idx, protocol.SkillGrepParams{Skill: "g", Pattern: "the", Path: "./references/../references", IgnoreCase: true, MaxMatches: 1}); len(res.Matches) != 1 || res.FilesMatched != 1 {
		t.Fatalf("files matched at the limit: %d matches in %d files", len(res.Matches), res.FilesMatched)
	}
	if _, err := Grep(ctx, idx, protocol.SkillGrepParams{Skill: "g", Pattern: "x", Path: "../.."}); err == nil {
		t.Fatal("paths outside the skill must be rejected")
	}
	if _, err := Grep(ctx, idx, protocol.SkillGrepParams{Skill: "g", Pattern: "(", Regex: true}); err == nil {
		t.Fatal("invalid regex must be an error")
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Grep(cancelCtx, idx, protocol.SkillGrepParams{Skill: "g", Pattern: "token"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled skill grep err = %v, want context.Canceled", err)
	}
}

func TestReadDirectory(t *testing.T) {
	home := t.TempDir()
	srcs := DefaultSources(home)
	writeSkill(t, srcs[0].Dir, "d", "---\nname: d\n---", map[string]string{
		"references/a.md":     "a",
		"references/sub/b.md": "b",
		"scripts/run.sh":      "x",
	})
	idx := Scan(srcs)
	for _, p := range []string{"references", "references/"} {
		res, err := Read(idx, protocol.SkillReadParams{Skill: "d", Path: p})
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsDir || res.Path != "references" || len(res.Files) != 3 {
			t.Fatalf("%s: %+v", p, res)
		}
		for _, f := range res.Files {
			if !strings.HasPrefix(f.Path, "references/") {
				t.Fatalf("paths must stay relative to the skill: %s", f.Path)
			}
		}
	}
	for _, p := range []string{"./references/", "scripts/../references"} {
		res, err := Read(idx, protocol.SkillReadParams{Skill: "d", Path: p})
		if err != nil || res.Path != "references" || len(res.Files) != 3 {
			t.Fatalf("%s: %+v %v", p, res, err)
		}
	}
	if err := os.Symlink(filepath.Join(srcs[0].Dir, "d", "references"), filepath.Join(srcs[0].Dir, "d", "link")); err == nil {
		res, err := Read(idx, protocol.SkillReadParams{Skill: "d", Path: "link/"})
		if err != nil || res.Path != "references" || len(res.Files) != 3 {
			t.Fatalf("symlinked directory: %+v %v", res, err)
		}
	}
	root, err := Read(idx, protocol.SkillReadParams{Skill: "d", Path: "/"})
	if err != nil || !root.IsDir || len(root.Files) < 6 {
		t.Fatalf("root listing: %+v %v", root, err)
	}
}
