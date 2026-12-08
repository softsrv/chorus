package archtest

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	// schemeRE matches an external target such as https://, mailto: or tel:.
	schemeRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

// blankCodeSpans replaces every inline code span (including its backticks)
// in a block with spaces, keeping its line breaks, so links written inside
// one are not seen and line numbers still hold. A span may cross lines. A
// backtick run with no closing run of the same length is left as plain text,
// as in CommonMark.
func blankCodeSpans(block string) string {
	b := []byte(block)
	i := 0
	for i < len(b) {
		if b[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(b) && b[i+n] == '`' {
			n++
		}
		closeAt := -1
		for j := i + n; j < len(b); {
			if b[j] != '`' {
				j++
				continue
			}
			m := 0
			for j+m < len(b) && b[j+m] == '`' {
				m++
			}
			if m == n {
				closeAt = j
				break
			}
			j += m
		}
		if closeAt < 0 {
			i += n
			continue
		}
		for k := i; k < closeAt+n; k++ {
			if b[k] != '\n' {
				b[k] = ' '
			}
		}
		i = closeAt + n
	}
	return string(b)
}

// linkTarget reduces the text inside (...) to a filesystem path relative to
// the linking file, and reports false for targets the guard does not check:
// empty, anchor-only and external ones. A title and a #fragment or ?query are
// stripped.
func linkTarget(raw string) (string, bool) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return "", false
	}
	target := strings.Trim(fields[0], "<>")
	if target == "" || strings.HasPrefix(target, "#") || schemeRE.MatchString(target) {
		return "", false
	}
	if i := strings.IndexAny(target, "#?"); i >= 0 {
		target = target[:i]
	}
	if target == "" {
		return "", false
	}
	if dec, err := url.PathUnescape(target); err == nil {
		target = dec
	}
	return target, true
}

// deadLinks returns one "rel:line -> target" entry for each relative inline
// link in content (the markdown file at repoRoot/rel) whose target is neither
// a file nor a directory, and the number of links it checked. Fenced code
// blocks and inline code spans are not read. Links and code spans may wrap
// across lines, so content is read a block at a time; a miss reports the line
// its '[' opens on.
func deadLinks(repoRoot, rel, content string) ([]string, int) {
	var misses []string
	checked := 0
	for _, blk := range markdownBlocks(content) {
		for _, l := range inlineLinks(blankCodeSpans(blk.text)) {
			target, ok := linkTarget(l.raw)
			if !ok {
				continue
			}
			checked++
			var path string
			if strings.HasPrefix(target, "/") {
				path = filepath.Join(repoRoot, filepath.FromSlash(target))
			} else {
				path = filepath.Join(repoRoot, filepath.Dir(filepath.FromSlash(rel)), filepath.FromSlash(target))
			}
			if _, err := os.Stat(path); err != nil {
				misses = append(misses, fmt.Sprintf("%s:%d -> %s", rel, blk.line+l.line, target))
			}
		}
	}
	return misses, checked
}

// mdBlock is a run of consecutive lines outside fenced code, between blank
// lines or fence boundaries; line is the 1-based line its text starts on.
type mdBlock struct {
	text string
	line int
}

// markdownBlocks splits content into the blocks inline markup can span: it
// breaks at blank lines (container markers aside) and at fence lines, and
// drops fenced code, whose fences may sit inside blockquotes or list items.
func markdownBlocks(content string) []mdBlock {
	var blocks []mdBlock
	var cur []string
	curStart := 0
	flush := func() {
		if len(cur) > 0 {
			blocks = append(blocks, mdBlock{text: strings.Join(cur, "\n"), line: curStart})
			cur = nil
		}
	}
	fence := ""
	for n, line := range strings.Split(content, "\n") {
		trimmed := stripContainers(line)
		if marker := fenceMarker(trimmed); marker != "" {
			switch {
			case fence == "":
				fence = marker
			case marker[0] == fence[0] && len(marker) >= len(fence) && strings.TrimSpace(trimmed) == marker:
				fence = ""
			}
			flush()
			continue
		}
		if fence != "" {
			continue
		}
		if strings.TrimSpace(trimmed) == "" {
			flush()
			continue
		}
		if len(cur) == 0 {
			curStart = n + 1
		}
		cur = append(cur, line)
	}
	flush()
	return blocks
}

// inlineLink is one [label](dest) found in a block: raw is the text between
// the parentheses and line is the 0-based line within the block its '['
// opens on.
type inlineLink struct {
	raw  string
	line int
}

// inlineLinks finds every inline link and image link in block (code spans
// already blanked). The label may hold nested balanced brackets and line
// breaks; the destination may hold balanced parentheses. A backslash escapes
// the next byte. Links nested in a label (an image inside a link) are found too.
func inlineLinks(block string) []inlineLink {
	var links []inlineLink
	b := []byte(block)
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' {
			i++
			continue
		}
		if b[i] != '[' {
			continue
		}
		closeLabel := matchClose(b, i, '[', ']')
		if closeLabel < 0 || closeLabel+1 >= len(b) || b[closeLabel+1] != '(' {
			continue
		}
		closeDest := matchClose(b, closeLabel+1, '(', ')')
		if closeDest < 0 {
			continue
		}
		links = append(links, inlineLink{
			raw:  string(b[closeLabel+2 : closeDest]),
			line: strings.Count(block[:i], "\n"),
		})
	}
	return links
}

// matchClose returns the index of the close byte that balances the open byte
// at b[at], skipping backslash-escaped bytes, or -1 when there is none.
func matchClose(b []byte, at int, open, close byte) int {
	depth := 0
	for j := at; j < len(b); j++ {
		switch b[j] {
		case '\\':
			j++
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// stripContainers removes the leading indentation, blockquote markers (>)
// and list-item markers (-, *, +, 1. or 1)) that put a line inside a
// Markdown container, so a fence opened or closed inside a blockquote or a
// list item is still recognised as one.
func stripContainers(line string) string {
	for {
		s := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(s, ">") {
			line = s[1:]
			continue
		}
		if n := listMarkerLen(s); n > 0 {
			line = s[n:]
			continue
		}
		return s
	}
}

// listMarkerLen returns the length of the list-item marker s starts with
// (a bullet, or up to nine digits and . or ), followed by a space, a tab or
// the end of the line), or 0 when s does not start with one.
func listMarkerLen(s string) int {
	n := 0
	switch {
	case s != "" && strings.ContainsRune("-*+", rune(s[0])):
		n = 1
	default:
		for n < len(s) && n < 9 && s[n] >= '0' && s[n] <= '9' {
			n++
		}
		if n == 0 || n >= len(s) || (s[n] != '.' && s[n] != ')') {
			return 0
		}
		n++
	}
	if n < len(s) && s[n] != ' ' && s[n] != '\t' {
		return 0
	}
	return n
}

// fenceMarker returns the run of three or more backticks or tildes a fence
// line starts with, or "" when the line is not a fence line.
func fenceMarker(trimmed string) string {
	for _, c := range []byte{'`', '~'} {
		n := 0
		for n < len(trimmed) && trimmed[n] == c {
			n++
		}
		if n >= 3 {
			return trimmed[:n]
		}
	}
	return ""
}

// markdownFiles lists every .md file git tracks under repoRoot, as slash
// paths relative to it. The tracked set, not the disk, is the repo's docs:
// an untracked draft is not scanned and no tracked file is skipped. It fails
// the test with git's stderr when git fails or lists no files.
func markdownFiles(t *testing.T, repoRoot string) []string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("git", "-C", repoRoot, "ls-files", "-z", "--", "*.md")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files in %s: %v: %s", repoRoot, err, strings.TrimSpace(stderr.String()))
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		t.Fatalf("git ls-files in %s listed no .md files: the guard is vacuous (stderr: %q)", repoRoot, strings.TrimSpace(stderr.String()))
	}
	sort.Strings(files)
	return files
}

func TestMarkdownLinksResolve(t *testing.T) {
	repoRoot, _ := moduleRoot(t)

	files := markdownFiles(t, repoRoot)

	var misses []string
	checked := 0
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("reading %s: %v", rel, err)
		}
		m, n := deadLinks(repoRoot, rel, string(data))
		misses = append(misses, m...)
		checked += n
	}
	if checked == 0 {
		t.Fatal("no relative markdown links were checked: the guard is vacuous")
	}
	if len(misses) > 0 {
		t.Errorf("%d relative markdown link(s) point at a missing file or directory:\n%s", len(misses), strings.Join(misses, "\n"))
	}

	t.Run("ADRIndexHasNoTemplateLink", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join(repoRoot, "docs", "adr", "README.md"))
		if err != nil {
			t.Fatalf("reading docs/adr/README.md: %v", err)
		}
		// The old rows sat in code spans, which the guard skips, so pin them.
		if strings.Contains(string(data), "](NNNN-kebab-title.md)") {
			t.Error("docs/adr/README.md still links to the nonexistent NNNN-kebab-title.md")
		}
	})

	t.Run("TrackedSetOnly", func(t *testing.T) {
		root := t.TempDir()
		git := func(args ...string) {
			t.Helper()
			out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
		git("init", "-q")
		for _, f := range []string{"bin/tracked.md", "draft.md", "tmp/notes.txt"} {
			if err := os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, f), []byte("[x](missing.md)\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		git("add", "bin/tracked.md", "tmp/notes.txt")
		got := markdownFiles(t, root)
		if strings.Join(got, ",") != "bin/tracked.md" {
			t.Errorf("markdownFiles = %q, want only the tracked bin/tracked.md (not the untracked draft.md)", got)
		}
	})

	t.Run("Fixtures", func(t *testing.T) {
		root := t.TempDir()
		for _, f := range []string{"docs/real.md", "top.md"} {
			if err := os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, f), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(filepath.Join(root, "docs", "adr"), 0o755); err != nil {
			t.Fatal(err)
		}

		tests := []struct {
			name    string
			content string
			want    []string
			checked int
		}{
			{"missing file is flagged", "see [x](missing.md)\n", []string{"docs/page.md:1 -> missing.md"}, 1},
			{"line number is reported", "a\n\nb [x](nope.md)\n", []string{"docs/page.md:3 -> nope.md"}, 1},
			{"every miss is reported", "[a](one.md) [b](two.md)\n[c](real.md)\n", []string{"docs/page.md:1 -> one.md", "docs/page.md:1 -> two.md"}, 3},
			{"existing sibling file", "[x](real.md)\n", nil, 1},
			{"existing directory", "[x](adr/)\n[y](adr)\n", nil, 2},
			{"repo-root target", "[x](/top.md)\n", nil, 1},
			{"repo-root target missing", "[x](/docs/top.md)\n", []string{"docs/page.md:1 -> /docs/top.md"}, 1},
			{"parent-relative target", "[x](../top.md)\n", nil, 1},
			{"fragment stripped", "[x](real.md#section)\n", nil, 1},
			{"fragment on missing file", "[x](gone.md#section)\n", []string{"docs/page.md:1 -> gone.md"}, 1},
			{"title stripped", "[x](real.md \"The title\")\n", nil, 1},
			{"anchor only", "[x](#section)\n", nil, 0},
			{"https link", "[x](https://example.com/missing.md)\n", nil, 0},
			{"mailto link", "[x](mailto:a@example.com)\n", nil, 0},
			{"empty target", "[x]()\n", nil, 0},
			{"image link", "![alt](pic.png)\n", []string{"docs/page.md:1 -> pic.png"}, 1},
			{"inline code span", "`[x](missing.md)` and ``[y](`gone.md)``\n", nil, 0},
			{"unclosed backtick is plain text", "a ` b [x](missing.md)\n", []string{"docs/page.md:1 -> missing.md"}, 1},
			{"link after code span", "`code` [x](missing.md)\n", []string{"docs/page.md:1 -> missing.md"}, 1},
			{"fenced block", "```\n[x](missing.md)\n```\n", nil, 0},
			{"fenced block with info string", "```md\n[x](missing.md)\n```\n[y](gone.md)\n", []string{"docs/page.md:4 -> gone.md"}, 1},
			{"tilde fence", "~~~\n[x](missing.md)\n~~~\n", nil, 0},
			{"fence in blockquote", "> ```md\n> [x](missing.md)\n> ```\n[y](gone.md)\n", []string{"docs/page.md:4 -> gone.md"}, 1},
			{"fence in nested blockquote", ">> ~~~\n>> [x](missing.md)\n>> ~~~\n", nil, 0},
			{"fence in list item", "- ```\n  [x](missing.md)\n  ```\n1. ```\n   [y](gone.md)\n   ```\n", nil, 0},
			{"fence in list in blockquote", "> - ```\n>   [x](missing.md)\n>   ```\n", nil, 0},
			{"thematic break is not a list marker", "***\n[x](missing.md)\n", []string{"docs/page.md:2 -> missing.md"}, 1},
			{"label wraps across lines", "intro\nsee [API\nreference](missing.md) here\n", []string{"docs/page.md:2 -> missing.md"}, 1},
			{"wrapped label in blockquote", "> see [API\n> reference](missing.md)\n", []string{"docs/page.md:1 -> missing.md"}, 1},
			{"line after wrapped link", "[a\nb](real.md)\n[c](gone.md)\n", []string{"docs/page.md:3 -> gone.md"}, 2},
			{"title on next line", "[x](missing.md\n\"title\")\n", []string{"docs/page.md:1 -> missing.md"}, 1},
			{"nested brackets in label", "[see [the] docs](missing.md)\n", []string{"docs/page.md:1 -> missing.md"}, 1},
			{"balanced parens in target", "[x](file_(v2).md)\n", []string{"docs/page.md:1 -> file_(v2).md"}, 1},
			{"image inside link", "[![alt](pic.png)](real.md)\n", []string{"docs/page.md:1 -> pic.png"}, 2},
			{"escaped bracket is not a link", "\\[x](missing.md)\n", nil, 0},
			{"blank line ends a label", "[x\n\ny](missing.md)\n", nil, 0},
			{"code span across lines", "show `the syntax\n[x](missing.md)` here\n[y](gone.md)\n", []string{"docs/page.md:3 -> gone.md"}, 1},
			{"code span does not cross a blank line", "a `b\n\n[x](missing.md)` c\n", []string{"docs/page.md:3 -> missing.md"}, 1},
			{"longer fence not closed by shorter", "````\n```\n[x](missing.md)\n````\n", nil, 0},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got, checked := deadLinks(root, "docs/page.md", tc.content)
				if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
					t.Errorf("misses = %q, want %q", got, tc.want)
				}
				if checked != tc.checked {
					t.Errorf("checked = %d, want %d", checked, tc.checked)
				}
			})
		}
	})
}
