package skills

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jtsang4/lanesh/internal/files"
	"github.com/jtsang4/lanesh/internal/protocol"
)

// Grep searches the text files of a skill (or one file or directory in it)
// for a literal string or, with Regex, an RE2 regular expression.
func Grep(ctx context.Context, idx protocol.SkillIndex, p protocol.SkillGrepParams) (protocol.SkillGrepResult, error) {
	s, ok := Find(idx, p.Skill)
	if !ok {
		return protocol.SkillGrepResult{}, fmt.Errorf("skill %q: %w", p.Skill, ErrNotFound)
	}
	root, err := filepath.EvalSymlinks(s.Path)
	if err != nil {
		return protocol.SkillGrepResult{}, fmt.Errorf("%s: %w", s.Path, ErrNotFound)
	}
	start := root
	if rel := filepath.Clean(filepath.FromSlash(strings.TrimSuffix(p.Path, "/"))); p.Path != "" && rel != "." {
		if !filepath.IsLocal(rel) {
			return protocol.SkillGrepResult{}, ErrOutside
		}
		if start, err = within(s.Path, rel); err != nil {
			return protocol.SkillGrepResult{}, err
		}
	}
	r, err := files.GrepWalk(ctx, root, start, protocol.FileGrepParams{
		Pattern:    p.Pattern,
		Regex:      p.Regex,
		IgnoreCase: p.IgnoreCase,
		Glob:       p.Glob,
		MaxMatches: p.MaxMatches,
	})
	if err != nil {
		return protocol.SkillGrepResult{}, err
	}
	return protocol.SkillGrepResult{
		Skill:         s.Name,
		Matches:       r.Matches,
		FilesSearched: r.FilesSearched,
		FilesMatched:  r.FilesMatched,
		Truncated:     r.Truncated,
		Skipped:       r.Skipped,
	}, nil
}
