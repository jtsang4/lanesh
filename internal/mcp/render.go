package mcp

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tool results are plain text, framed so that an agent can tell when
// something is missing:
//
//   - the first line starts with "[lanesh]" and states what follows;
//   - sections (files, command output) open with "[lanesh] begin …" and close
//     with "[lanesh] end …";
//   - wherever Lanesh itself leaves something out, a "[lanesh] …" line says
//     how much and how to get it;
//   - the last line is always EndMarker. If an agent does not see it, or sees
//     a begin without its end, its client cut the result.
//
// Results are kept within a budget so that common client limits (Claude Code
// and Codex cap tool output at roughly 10–25k tokens) are rarely reached.

// EndMarker is the last line of every tool result.
const EndMarker = "[lanesh] end of result"

// Budgets, in estimated tokens or bytes. Defaults stay safely below the ~10 KB
// inline ceiling of clients that spill larger MCP tool results to disk.
const (
	resultBudget       = 7000    // a whole result, in estimated tokens
	skillsBudget       = 2800    // the skill list inside describe_machine, in estimated tokens
	descMaxRunes       = 140     // skill descriptions in lists
	fileReadBudget     = 8 << 10 // default bytes read from a file or job at once
	execMaxOutput      = 8_000   // combined stdout+stderr bytes shown inline by exec
	grepResultBytes    = 8_500   // inline byte cap for grep match lines
	todoInlineBytes    = 8_500   // inline byte cap for get_todo(id)
	projectInlineBytes = 8_000   // inline byte cap for project context in get_project
	editDiffBytes      = 3 << 10 // max unified diff bytes returned by update_todo / update_project
)

// estimateTokens approximates the token count of s: about four ASCII
// characters per token and one token per CJK or other wide character.
func estimateTokens(s string) int {
	ascii, wide := 0, 0
	for _, r := range s {
		if r < 0x80 {
			ascii++
		} else {
			wide++
		}
	}
	return ascii/4 + wide
}

// text accumulates a framed tool result and optional non-text attachments
// (such as native MCP ImageContent for raster images).
type text struct {
	b     strings.Builder
	extra []mcp.Content
}

func (t *text) line(format string, a ...any) {
	fmt.Fprintf(&t.b, format, a...)
	t.b.WriteByte('\n')
}

func (t *text) raw(s string) {
	t.b.WriteString(s)
	if !strings.HasSuffix(s, "\n") {
		t.b.WriteByte('\n')
	}
}

func (t *text) addImage(data []byte, mime string) {
	t.extra = append(t.extra, &mcp.ImageContent{Data: data, MIMEType: mime})
}

func (t *text) tokens() int { return estimateTokens(t.b.String()) }

// result finishes the text with EndMarker and wraps it in a tool result.
func (t *text) result() *mcp.CallToolResult {
	t.b.WriteString(EndMarker)
	content := make([]mcp.Content, 0, 1+len(t.extra))
	content = append(content, &mcp.TextContent{Text: t.b.String()})
	content = append(content, t.extra...)
	return &mcp.CallToolResult{Content: content}
}

// String returns the framed text with EndMarker, for errors.
func (t *text) String() string { return t.b.String() + EndMarker }

// shorten cuts s to at most n runes, marking the cut with an ellipsis.
func shorten(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// size formats a byte count for humans.
func size(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
}

// sliceText returns up to maxBytes of s starting at byte offset, aligned to
// UTF-8 rune boundaries and snapping the end back to a newline when one lies
// in the second half of the slice.
func sliceText(s string, offset, maxBytes int) (chunk string, start, end int) {
	if offset < 0 {
		offset = 0
	}
	if offset >= len(s) {
		return "", len(s), len(s)
	}
	start = offset
	for start < len(s) && s[start]&0xC0 == 0x80 {
		start++
	}
	if maxBytes <= 0 || start+maxBytes >= len(s) {
		return s[start:], start, len(s)
	}
	end = start + maxBytes
	for end > start && s[end]&0xC0 == 0x80 {
		end--
	}
	if end == start {
		_, w := utf8.DecodeRuneInString(s[start:])
		end = start + w
		return s[start:end], start, end
	}
	if nl := strings.LastIndexByte(s[start:end], '\n'); nl >= (end-start)/2 {
		end = start + nl + 1
	}
	return s[start:end], start, end
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
