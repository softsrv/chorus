package archtest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	mdast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

const (
	rollbackAnchor     = "rolling-back"
	rollbackCIADR      = "docs/adr/0004-ci-and-image-pipeline.md"
	rollbackMigrateADR = "docs/adr/0006-migrations-run-as-a-pre-deploy-job.md"
)

type rollbackDocs struct {
	readme, ciADR, migrateADR string
}

func rollbackMarkdown(src []byte) mdast.Node {
	return goldmark.New(goldmark.WithParserOptions(parser.WithAutoHeadingID())).Parser().Parse(text.NewReader(src))
}

// rollbackSection ends at the next heading at the same or a higher level.
func rollbackSection(heading *mdast.Heading) []mdast.Node {
	var blocks []mdast.Node
	for n := heading.NextSibling(); n != nil; n = n.NextSibling() {
		if h, ok := n.(*mdast.Heading); ok && h.Level <= heading.Level {
			break
		}
		blocks = append(blocks, n)
	}
	return blocks
}

func rollbackHasLink(blocks []mdast.Node, destination string) bool {
	for _, n := range blocks {
		found := false
		// This visitor never returns an error.
		_ = mdast.Walk(n, func(child mdast.Node, entering bool) (mdast.WalkStatus, error) {
			if link, ok := child.(*mdast.Link); entering && ok && string(link.Destination) == destination {
				found = true
				return mdast.WalkStop, nil
			}
			return mdast.WalkContinue, nil
		})
		if found {
			return true
		}
	}
	return false
}

func checkRollbackStructure(docs rollbackDocs) ([]mdast.Node, error) {
	src := []byte(docs.readme)
	root := rollbackMarkdown(src)
	var rollback *mdast.Heading
	var migrations []mdast.Node
	var section string
	count := 0
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		h, ok := n.(*mdast.Heading)
		if !ok {
			continue
		}
		title := inlineText(h, src)
		switch {
		case h.Level <= 2:
			section = ""
			if h.Level == 2 {
				section = title
				if section == "Migrations" {
					migrations = append(migrations, rollbackSection(h)...)
				}
			}
		case h.Level == 3 && title == "Rolling back" && section == "Deploying (Cloud Run)":
			rollback = h
			count++
		}
	}
	if count != 1 {
		return nil, fmt.Errorf("README: want exactly one Rolling back H3 under Deploying (Cloud Run), found %d", count)
	}
	id, _ := rollback.AttributeString("id")
	if anchor, ok := id.([]byte); !ok || string(anchor) != rollbackAnchor {
		return nil, fmt.Errorf("README: Rolling back H3 must own the #%s anchor", rollbackAnchor)
	}
	if !rollbackHasLink(migrations, "#"+rollbackAnchor) {
		return nil, fmt.Errorf("README Migrations must link to #%s", rollbackAnchor)
	}
	for _, adr := range []struct{ path, body string }{{rollbackCIADR, docs.ciADR}, {rollbackMigrateADR, docs.migrateADR}} {
		want := "../../README.md#" + rollbackAnchor
		if !rollbackHasLink([]mdast.Node{rollbackMarkdown([]byte(adr.body))}, want) {
			return nil, fmt.Errorf("%s must link to %s", adr.path, want)
		}
	}
	return rollbackSection(rollback), nil
}

func TestRollbackDocDeclared(t *testing.T) {
	root := moduleRoot(t)
	docs := rollbackDocs{
		readme:     readRepoFile(t, root, "README.md"),
		ciADR:      readRepoFile(t, root, rollbackCIADR),
		migrateADR: readRepoFile(t, root, rollbackMigrateADR),
	}
	t.Run("Structure", func(t *testing.T) {
		if _, err := checkRollbackStructure(docs); err != nil {
			t.Fatal(err)
		}
		const heading = "### Rolling back\n"
		const link = "[Rolling back](#rolling-back)"
		const adrLink = "[Rolling back](../../README.md#rolling-back)"
		for _, tc := range []struct {
			name, file, old, replacement, want string
		}{
			{"missing heading", "README", heading, "", "found 0"},
			{"wrong level", "README", heading, "#### Rolling back\n", "found 0"},
			{"misplaced heading", "README", heading, "## Other\n\n" + heading, "found 0"},
			{"duplicate heading", "README", heading, heading + "\n" + heading, "found 2"},
			{"literal heading", "README", heading, "```md\n" + heading + "```\n", "found 0"},
			{"shadowed anchor", "README", "## Migrations", "### Rolling back\n\n## Migrations", "must own the #rolling-back anchor"},
			{"wrong Migrations link", "README", link, "[Rolling back](#logs)", "README Migrations"},
			{"literal Migrations link", "README", link, "`" + link + "`", "README Migrations"},
			{"misplaced Migrations link", "README", link, "\n\n## Other\n\n" + link, "README Migrations"},
			{"wrong CI ADR link", rollbackCIADR, adrLink, "[Rolling back](../../README.md)", rollbackCIADR},
			{"literal migration ADR link", rollbackMigrateADR, adrLink, "`" + adrLink + "`", rollbackMigrateADR},
		} {
			t.Run(tc.name, func(t *testing.T) {
				changed := docs
				switch tc.file {
				case "README":
					changed.readme = replaceRollbackFixture(t, docs.readme, tc.old, tc.replacement)
				case rollbackCIADR:
					changed.ciADR = replaceRollbackFixture(t, docs.ciADR, tc.old, tc.replacement)
				case rollbackMigrateADR:
					changed.migrateADR = replaceRollbackFixture(t, docs.migrateADR, tc.old, tc.replacement)
				}
				_, err := checkRollbackStructure(changed)
				assertRollbackError(t, err, tc.want)
			})
		}
	})
}

func replaceRollbackFixture(t *testing.T, src, old, replacement string) string {
	t.Helper()
	if !strings.Contains(src, old) {
		t.Fatalf("fixture text %q not found", old)
	}
	return strings.Replace(src, old, replacement, 1)
}

func assertRollbackError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want a diagnostic containing %q", err, want)
	}
}
