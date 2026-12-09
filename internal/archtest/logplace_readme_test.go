package archtest

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"

	"github.com/yuin/goldmark"
	mdast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// inlineText returns the text of n's direct Text and String children.
func inlineText(n mdast.Node, src []byte) string {
	var b strings.Builder
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch t := c.(type) {
		case *mdast.Text:
			b.Write(t.Segment.Value(src))
		case *mdast.String:
			b.Write(t.Value)
		}
	}
	return b.String()
}

// inlineTokens returns n's inline content in order: each code span as one
// token, and the text of every other inline (links and emphasis included) as
// text, with a line break read as a space.
func inlineTokens(n mdast.Node, src []byte) ([]paragraphToken, error) {
	var out []paragraphToken
	addText := func(s string) {
		if k := len(out); k > 0 && !out[k-1].span {
			out[k-1].value += s
			return
		}
		out = append(out, paragraphToken{value: s})
	}
	err := mdast.Walk(n, func(c mdast.Node, entering bool) (mdast.WalkStatus, error) {
		if !entering || c == n {
			return mdast.WalkContinue, nil
		}
		switch t := c.(type) {
		case *mdast.CodeSpan:
			out = append(out, paragraphToken{value: strings.TrimSpace(inlineText(t, src)), span: true})
			return mdast.WalkSkipChildren, nil
		case *mdast.Text:
			addText(string(t.Segment.Value(src)))
			if t.SoftLineBreak() || t.HardLineBreak() {
				addText(" ")
			}
		case *mdast.String:
			addText(string(t.Value))
		}
		return mdast.WalkContinue, nil
	})
	return out, err
}

// codeBlock is one fenced code block of the Logs section: its trimmed content
// and the byte range of its content in the README.
type codeBlock struct {
	content     string
	start, stop int
}

// logsSection is what a reader sees of the README's "### Logs" section under
// "## Deploying (Cloud Run)": its code spans and its fenced code blocks.
type logsSection struct {
	spans     map[string]bool
	blocks    []codeBlock
	sentences []sentence // the sentences of its paragraphs, outside code blocks
	// raw is the section's Markdown source, from the line after its heading
	// up to the next heading of level 3 or less (or the end), with the HTML
	// comments of real HTML nodes blanked (blankHTMLComments); code keeps
	// its text as displayed. rawLine is the README line raw starts on.
	raw     string
	rawLine int
}

// lineStart returns the offset of the start of the line holding offset i.
func lineStart(src []byte, i int) int {
	return bytes.LastIndexByte(src[:i], '\n') + 1
}

// lastStop returns the largest end offset of any line segment of n or its
// descendants, or -1 when none has one.
func lastStop(n mdast.Node) (int, error) {
	stop := -1
	err := mdast.Walk(n, func(c mdast.Node, entering bool) (mdast.WalkStatus, error) {
		if !entering || c.Type() == mdast.TypeInline {
			return mdast.WalkContinue, nil
		}
		if l := c.Lines(); l.Len() > 0 && l.At(l.Len()-1).Stop > stop {
			stop = l.At(l.Len() - 1).Stop
		}
		return mdast.WalkContinue, nil
	})
	return stop, err
}

// blankHTMLComments blanks, in buf (a copy of the source n was parsed from),
// every HTML comment inside a real Markdown HTML node under n: an HTML block
// or inline raw HTML. Code blocks and code spans are not HTML nodes, so a
// comment shown as code stays as displayed. Each blanked byte other than a
// newline becomes a space, so lines and columns stay true.
func blankHTMLComments(n mdast.Node, buf []byte) error {
	blank := func(start, stop int) {
		for _, loc := range htmlCommentRE.FindAllIndex(buf[start:stop], -1) {
			for i := start + loc[0]; i < start+loc[1]; i++ {
				if buf[i] != '\n' {
					buf[i] = ' '
				}
			}
		}
	}
	return mdast.Walk(n, func(c mdast.Node, entering bool) (mdast.WalkStatus, error) {
		if !entering {
			return mdast.WalkContinue, nil
		}
		switch v := c.(type) {
		case *mdast.HTMLBlock:
			lines := v.Lines()
			if lines.Len() == 0 {
				return mdast.WalkSkipChildren, nil
			}
			stop := lines.At(lines.Len() - 1).Stop
			if v.HasClosure() {
				stop = v.ClosureLine.Stop
			}
			blank(lines.At(0).Start, stop)
			return mdast.WalkSkipChildren, nil
		case *mdast.RawHTML:
			if v.Segments.Len() > 0 {
				blank(v.Segments.At(0).Start, v.Segments.At(v.Segments.Len()-1).Stop)
			}
			return mdast.WalkSkipChildren, nil
		}
		return mdast.WalkContinue, nil
	})
}

// parseLogsSection parses the README as Markdown and returns the content of
// the one "### Logs" heading under "## Deploying (Cloud Run)", up to the next
// heading of level 3 or less. A heading inside an HTML comment or a code
// block is not a heading, so a hidden section is absent, and a '#' line in a
// code block never ends the section.
func parseLogsSection(src []byte) (logsSection, error) {
	doc := goldmark.New().Parser().Parse(text.NewReader(src))
	var section []mdast.Node
	var logsHeading, nextHeading *mdast.Heading
	h2, found, in := "", 0, false
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		if h, ok := n.(*mdast.Heading); ok {
			if h.Level <= 3 {
				if in && nextHeading == nil {
					nextHeading = h
				}
				in = false
			}
			if h.Level <= 2 {
				h2 = strings.TrimSpace(inlineText(h, src))
			}
			if h.Level == 3 && h2 == "Deploying (Cloud Run)" && strings.TrimSpace(inlineText(h, src)) == "Logs" {
				found++
				in = true
				logsHeading = h
				continue
			}
		}
		if in {
			section = append(section, n)
		}
	}
	switch found {
	case 0:
		return logsSection{}, fmt.Errorf("README.md has no visible \"### Logs\" heading under \"## Deploying (Cloud Run)\"")
	case 1:
	default:
		return logsSection{}, fmt.Errorf("README.md has %d \"### Logs\" headings under \"## Deploying (Cloud Run)\"; the guard needs one", found)
	}
	// The raw range runs from the line after the Logs heading to the start of
	// the next heading's line. An empty heading has no line segment, so the
	// range then ends after the section's last block.
	start := len(src)
	if i := bytes.IndexByte(src[logsHeading.Lines().At(0).Stop:], '\n'); i >= 0 {
		start = logsHeading.Lines().At(0).Stop + i + 1
	}
	stop := len(src)
	if nextHeading != nil {
		if nextHeading.Lines().Len() > 0 {
			stop = lineStart(src, nextHeading.Lines().At(0).Start)
		} else {
			stop = start
			for _, n := range section {
				s, err := lastStop(n)
				if err != nil {
					return logsSection{}, fmt.Errorf("README Logs section cannot be walked as markdown: %w", err)
				}
				if s > stop {
					stop = s
				}
			}
		}
	}
	// Only real HTML comment nodes are hidden; code shows a comment as text.
	shown := append([]byte(nil), src...)
	for _, n := range section {
		if err := blankHTMLComments(n, shown); err != nil {
			return logsSection{}, fmt.Errorf("README Logs section cannot be walked as markdown: %w", err)
		}
	}
	out := logsSection{
		spans:   map[string]bool{},
		raw:     string(shown[start:stop]),
		rawLine: bytes.Count(src[:start], []byte("\n")) + 1,
	}
	for _, top := range section {
		err := mdast.Walk(top, func(n mdast.Node, entering bool) (mdast.WalkStatus, error) {
			if !entering {
				return mdast.WalkContinue, nil
			}
			switch v := n.(type) {
			case *mdast.Paragraph, *mdast.TextBlock:
				tokens, err := inlineTokens(v, src)
				if err != nil {
					return mdast.WalkStop, err
				}
				for _, tok := range tokens {
					if tok.span {
						out.spans[tok.value] = true
					}
				}
				out.sentences = append(out.sentences, splitSentences(tokens)...)
				return mdast.WalkSkipChildren, nil
			case *mdast.CodeSpan:
				out.spans[strings.TrimSpace(inlineText(v, src))] = true
				return mdast.WalkSkipChildren, nil
			case *mdast.FencedCodeBlock:
				lines := v.Lines()
				if lines.Len() == 0 {
					return mdast.WalkSkipChildren, nil
				}
				var b strings.Builder
				for i := 0; i < lines.Len(); i++ {
					seg := lines.At(i)
					b.Write(seg.Value(src))
				}
				out.blocks = append(out.blocks, codeBlock{
					content: strings.TrimSpace(b.String()),
					start:   lines.At(0).Start,
					stop:    lines.At(lines.Len() - 1).Stop,
				})
				return mdast.WalkSkipChildren, nil
			}
			return mdast.WalkContinue, nil
		})
		if err != nil {
			return logsSection{}, fmt.Errorf("README Logs section cannot be walked as markdown: %w", err)
		}
	}
	return out, nil
}

// checkLogPlace returns one problem per way the README Logs section, the
// deploy units, ci.yml's region and the logger call sites disagree. An empty
// result means the declaration holds. Each unit's filter must be a fenced
// code block whose whole content is the exact filter; the project and region
// must each be a whole code span, and the project must appear in the
// section's source once; every mention of a unit label anywhere in the README
// must sit inside one of those exact filter blocks; and no line of the
// section's source may hold a retention period, log bucket or IAM role token
// (forbiddenTokens).
func checkLogPlace(units []deployUnit, ciYAML, readme, mainGo string) []string {
	if len(units) == 0 {
		return []string{"no Cloud Run Service or Job deploy unit found: the guard is vacuous"}
	}
	src := []byte(readme)
	sec, err := parseLogsSection(src)
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	var exact []codeBlock
	reported := map[string]bool{}
	for _, u := range units {
		found := false
		for _, b := range sec.blocks {
			if b.content == u.filter() {
				found = true
				exact = append(exact, b)
			}
		}
		if !found {
			problems = append(problems, fmt.Sprintf("README Logs section lacks a fenced code block holding exactly the filter for %s %s: %s", u.kind, u.name, u.filter()))
		}
		if !sec.spans[u.project] {
			problems = append(problems, fmt.Sprintf("README Logs section does not name project %s of %s %s as a code span", u.project, u.kind, u.name))
		}
	}
	for _, loc := range unitLabelRE.FindAllStringIndex(readme, -1) {
		inside := false
		for _, b := range exact {
			if loc[0] >= b.start && loc[1] <= b.stop {
				inside = true
				break
			}
		}
		if !inside {
			line := strings.Count(readme[:loc[0]], "\n") + 1
			lineText := strings.Split(readme, "\n")[line-1]
			problems = append(problems, fmt.Sprintf("README.md:%d: %s is mentioned outside an exact declared filter block (stale or unchecked): %s", line, readme[loc[0]:loc[1]], strings.TrimSpace(lineText)))
		}
	}
	for _, u := range units {
		if n := strings.Count(sec.raw, u.project); n > 1 && !reported[u.project] {
			reported[u.project] = true
			problems = append(problems, fmt.Sprintf("README Logs section names project %s %d times; state it once, in the destination sentence, so no copy can go stale", u.project, n))
		}
	}
	lines, tokens := forbiddenTokens(sec.raw)
	for i, tok := range tokens {
		line := sec.rawLine + lines[i] - 1
		problems = append(problems, fmt.Sprintf("README.md:%d: Logs section holds %q, a retention period, log bucket or IAM role; retention and read access are set in Google Cloud, not in this repo, so the section must not state them: %s", line, tok, strings.TrimSpace(strings.Split(sec.raw, "\n")[lines[i]-1])))
	}
	region, err := ciDeployRegion(ciYAML)
	if err != nil {
		problems = append(problems, err.Error())
	} else if !sec.spans[region] {
		problems = append(problems, fmt.Sprintf("README Logs section does not name region %s that ci.yml deploys to", region))
	}
	facts := append([]logFact(nil), logFacts...)
	seen := map[string]bool{}
	for _, u := range units {
		if seen[u.project] {
			continue
		}
		seen[u.project] = true
		f := destinationFact(u.project)
		if region != "" {
			f.spans = append(f.spans, region)
		}
		facts = append(facts, f)
	}
	for _, f := range facts {
		stated := false
		for _, s := range sec.sentences {
			if s.holds(f) {
				stated = true
				break
			}
		}
		if !stated {
			problems = append(problems, fmt.Sprintf("README Logs section does not say %s: no one sentence of its prose holds %s", f.what, f.needs()))
		}
	}
	problems = append(problems, checkStdout(mainGo)...)
	return problems
}

// isSelector reports whether e is the selector pkg.name.
func isSelector(e ast.Expr, pkg, name string) bool {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	return ok && id.Name == pkg && sel.Sel.Name == name
}

// checkStdout parses main.go and requires the live server call
// setupLogger(cfg.AppEnv, w) and the live migrate call runMigrate(..., w) to
// exist and each pass os.Stdout as w, so their JSON reaches Cloud Logging.
// Comments are not code, so a call kept in a comment does not count.
func checkStdout(mainGo string) []string {
	f, err := parser.ParseFile(token.NewFileSet(), "cmd/app/main.go", mainGo, parser.SkipObjectResolution)
	if err != nil {
		return []string{fmt.Sprintf("cmd/app/main.go does not parse, so its logger output cannot be checked: %v", err)}
	}
	type mode struct {
		call  string
		match func(*ast.CallExpr) bool
		found int
		bad   int
	}
	modes := []*mode{
		{call: "runMigrate(..., os.Stdout)", match: func(c *ast.CallExpr) bool {
			id, ok := ast.Unparen(c.Fun).(*ast.Ident)
			return ok && id.Name == "runMigrate" && len(c.Args) > 0
		}},
		{call: "setupLogger(cfg.AppEnv, os.Stdout)", match: func(c *ast.CallExpr) bool {
			id, ok := ast.Unparen(c.Fun).(*ast.Ident)
			return ok && id.Name == "setupLogger" && len(c.Args) == 2 && isSelector(c.Args[0], "cfg", "AppEnv")
		}},
	}
	for n := range ast.Preorder(f) {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			continue
		}
		for _, m := range modes {
			if m.match(c) {
				m.found++
				if !isSelector(c.Args[len(c.Args)-1], "os", "Stdout") {
					m.bad++
				}
			}
		}
	}
	var problems []string
	for _, m := range modes {
		switch {
		case m.found == 0:
			problems = append(problems, fmt.Sprintf("cmd/app/main.go has no live call %s: the logs would not reach stdout", m.call))
		case m.bad > 0:
			problems = append(problems, fmt.Sprintf("cmd/app/main.go has %d live call(s) not passing os.Stdout where %s is required: the logs would not reach stdout", m.bad, m.call))
		}
	}
	return problems
}
