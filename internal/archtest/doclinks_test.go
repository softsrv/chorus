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

	// goldmark is a CommonMark-compliant parser. The guard needs CommonMark's
	// own grammar for code spans, fences, containers, titles and reference
	// definitions to know what renders as a link: a hand-written scanner kept
	// missing real links. It is imported only by this test file.
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

var (
	// schemeRE matches an external target such as https://, mailto: or tel:.
	schemeRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

// decodeDestination applies CommonMark's decoding to a raw link destination:
// a backslash before punctuation yields that character, and entity and
// numeric character references yield their characters. goldmark's
// Destination keeps both undecoded (its renderer decodes them later). An
// escaped '&' stays literal: references are resolved only between escapes.
func decodeDestination(dest []byte) string {
	var out []byte
	start := 0
	flush := func(end int) {
		seg := util.ResolveNumericReferences(dest[start:end])
		out = append(out, util.ResolveEntityNames(seg)...)
	}
	for i := 0; i+1 < len(dest); i++ {
		if dest[i] == '\\' && util.IsPunct(dest[i+1]) {
			flush(i)
			out = append(out, dest[i+1])
			i++
			start = i + 1
		}
	}
	flush(len(dest))
	return string(out)
}

// linkTarget reduces a parsed link destination to a filesystem path relative
// to the linking file, and reports false for targets the guard does not
// check: empty, anchor-only and external ones (a scheme such as https: or
// mailto:, or a protocol-relative // URL). The destination is CommonMark-
// decoded first; then a #fragment or ?query is stripped and %-escapes are
// decoded.
func linkTarget(rawDest []byte) (string, bool) {
	target := decodeDestination(rawDest)
	if target == "" || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "//") || schemeRE.MatchString(target) {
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

// deadLinks returns one "rel:line -> target" entry for each relative link or
// image in content (the markdown file at repoRoot/rel) whose target is
// neither a file nor a directory, and the number of links it checked.
// content is parsed as CommonMark, so code spans, fenced and indented code,
// containers, titles and reference definitions follow the spec; autolinks
// and raw HTML are not links to it and are not checked. A miss reports the
// line its '[' opens on.
func deadLinks(repoRoot, rel, content string) ([]string, int) {
	src := []byte(content)
	doc := goldmark.New().Parser().Parse(text.NewReader(src))
	var misses []string
	checked := 0
	cursor := 0 // end offset of the last Text segment walked
	err := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		var dest []byte
		switch v := n.(type) {
		case *ast.Text:
			cursor = v.Segment.Stop
			return ast.WalkContinue, nil
		case *ast.Link:
			dest = v.Destination
		case *ast.Image:
			dest = v.Destination
		default:
			return ast.WalkContinue, nil
		}
		target, ok := linkTarget(dest)
		if !ok {
			return ast.WalkContinue, nil
		}
		checked++
		var path string
		if strings.HasPrefix(target, "/") {
			path = filepath.Join(repoRoot, filepath.FromSlash(target))
		} else {
			path = filepath.Join(repoRoot, filepath.Dir(filepath.FromSlash(rel)), filepath.FromSlash(target))
		}
		if _, err := os.Stat(path); err != nil {
			misses = append(misses, fmt.Sprintf("%s:%d -> %s", rel, linkLine(src, n, cursor), target))
		}
		return ast.WalkContinue, nil
	})
	if err != nil {
		// The walker above never returns an error; keep the failure visible.
		misses = append(misses, fmt.Sprintf("%s: walking markdown AST: %v", rel, err))
	}
	return misses, checked
}

// linkLine returns the 1-based line of the '[' that opens link (a Link or an
// Image), which inline nodes do not record. cursor is the end offset of the
// last Text segment before it. The opener is the last '[' between cursor and
// the start of the link's first Text descendant; with no Text descendant it
// is the first '[' after cursor; failing both, the enclosing block's first
// line is used.
func linkLine(src []byte, link ast.Node, cursor int) int {
	lineAt := func(off int) int { return bytes.Count(src[:off], []byte("\n")) + 1 }
	if t := firstText(link); t != nil && t.Segment.Start >= cursor {
		if i := bytes.LastIndexByte(src[cursor:t.Segment.Start], '['); i >= 0 {
			return lineAt(cursor + i)
		}
	} else if t == nil && cursor <= len(src) {
		if i := bytes.IndexByte(src[cursor:], '['); i >= 0 {
			return lineAt(cursor + i)
		}
	}
	for p := link.Parent(); p != nil; p = p.Parent() {
		if p.Type() == ast.TypeBlock && p.Lines().Len() > 0 {
			return lineAt(p.Lines().At(0).Start)
		}
	}
	return 1
}

// firstText returns the first *ast.Text below n in document order, or nil.
func firstText(n ast.Node) *ast.Text {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if t, ok := c.(*ast.Text); ok {
			return t
		}
		if t := firstText(c); t != nil {
			return t
		}
	}
	return nil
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
			{"backslash-escaped punctuation", "[x](real\\.md)\n", nil, 1},
			{"numeric character reference", "[x](re&#97;l.md)\n", nil, 1},
			{"hex character reference", "[x](re&#x61;l.md)\n", nil, 1},
			{"entity reference", "[x](real.md#a&amp;b)\n", nil, 1},
			{"escaped ampersand is literal, so # starts a fragment", "[x](re\\&#97;l.md)\n", []string{"docs/page.md:1 -> re&"}, 1},
			{"escaped target missing", "[x](gone\\.md)\n", []string{"docs/page.md:1 -> gone.md"}, 1},
			{"protocol-relative URL", "[x](//example.com/page)\n", nil, 0},
			{"escaped protocol-relative URL", "[x](\\/\\/example.com/page)\n", nil, 0},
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
			{"paren inside quoted title", "[API](missing.md \"API (preview\")\n", []string{"docs/page.md:1 -> missing.md"}, 1},
			{"stray backtick before heading", "a stray `\n# See [x](missing.md) and `code`\n", []string{"docs/page.md:2 -> missing.md"}, 1},
			{"blockquote fence ends with the quote", "> ```\n> [x](missing.md)\n\n[y](missing.md)\n", []string{"docs/page.md:4 -> missing.md"}, 1},
			{"indented code block", "text\n\n    [x](missing.md)\n", nil, 0},
			{"reference link", "[x][r]\n\n[r]: missing.md\n", []string{"docs/page.md:1 -> missing.md"}, 1},
			{"unresolved reference is not a link", "[x][nope]\n", nil, 0},
			// Out of scope: CommonMark does no inline parsing inside raw HTML blocks.
			{"raw HTML block", "<div>\n[x](missing.md)\n</div>\n", nil, 0},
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
