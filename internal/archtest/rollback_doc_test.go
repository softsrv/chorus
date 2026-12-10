package archtest

import (
	"fmt"
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	mdast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"gopkg.in/yaml.v3"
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
		if rollbackNodeHasLink(n, destination) {
			return true
		}
	}
	return false
}

func rollbackNodeHasLink(n mdast.Node, destination string) bool {
	if link, ok := n.(*mdast.Link); ok && string(link.Destination) == destination {
		return true
	}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if rollbackNodeHasLink(c, destination) {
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

type rollbackDeploy struct {
	manifests    map[string]string
	ci, makefile string
}

type rollbackFacts struct {
	service, job, repository string
}

var rollbackSHAImage = regexp.MustCompile(`^([a-z0-9][a-z0-9._/-]*):sha-\$\{\{ github\.sha \}\}$`)

func readRollbackFacts(deploy rollbackDeploy) (rollbackFacts, error) {
	var facts rollbackFacts
	units, problems := collectDeployUnits(deploy.manifests)
	if len(problems) != 0 {
		return facts, fmt.Errorf("deploy manifests: %s", strings.Join(problems, "; "))
	}
	for _, unit := range units {
		switch unit.file {
		case "deploy/service.yaml":
			if unit.kind == "Service" {
				facts.service = unit.name
			}
		case "deploy/migrate-job.yaml":
			if unit.kind == "Job" {
				facts.job = unit.name
			}
		}
	}
	if facts.service == "" || facts.job == "" {
		return facts, fmt.Errorf("rollback needs the Cloud Run Service in deploy/service.yaml and Job in deploy/migrate-job.yaml")
	}
	w, err := readCIWorkflow(deploy.ci, "IMAGE")
	if err != nil {
		return facts, err
	}
	if len(w.deployEnv) != 1 {
		return facts, fmt.Errorf("%s: jobs.deploy.env must declare IMAGE exactly once, found %d", ciPath, len(w.deployEnv))
	}
	value := w.deployEnv[0].value
	match := rollbackSHAImage.FindStringSubmatch(value.Value)
	if value.Kind != yaml.ScalarNode || value.Tag != "!!str" || match == nil {
		return facts, fmt.Errorf("%s: jobs.deploy.env.IMAGE must be a repository tagged with sha-${{ github.sha }}", ciPath)
	}
	facts.repository = match[1]
	rules, _, forbidden := parseCIMakeDeclarations(deploy.makefile)
	for _, target := range []string{"migrate-status", "migrate-down"} {
		entries := rules[target]
		if forbidden[target] || len(entries) != 1 || !entries[0].hasRecipe {
			return facts, fmt.Errorf("Makefile: %s needs one explicit rule with a recipe", target)
		}
	}
	return facts, nil
}

// These are explicit procedural clauses, not a bag of keywords: the code
// span must occupy its actual role in a paragraph or a schema step. Keep the
// clause declarations in sync when intentionally rewriting the procedure.
func checkRollbackRoles(blocks []mdast.Node, src []byte, facts rollbackFacts) error {
	paragraphs := map[string]bool{}
	steps := map[string]bool{}
	for _, b := range blocks {
		switch p := b.(type) {
		case *mdast.Paragraph:
			if err := addRollbackSentences(paragraphs, p, src); err != nil {
				return err
			}
		case *mdast.List:
			if !p.IsOrdered() {
				continue
			}
			for i := p.FirstChild(); i != nil; i = i.NextSibling() {
				for n := i.FirstChild(); n != nil; n = n.NextSibling() {
					switch n.Kind() {
					case mdast.KindParagraph, mdast.KindTextBlock:
						if err := addRollbackSentences(steps, n, src); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	for _, role := range []struct {
		where        map[string]bool
		clause, name string
	}{
		{paragraphs, "With authorized access to the production project, open the Cloud Run service `" + facts.service + "`.", "traffic recovery service " + facts.service},
		{paragraphs, "The pre-deploy migration job `" + facts.job + "` runs the selected image's `app migrate` before replacing the service.", "pre-deploy migration job " + facts.job},
		{paragraphs, "Use the earlier image from the repository `" + facts.repository + "` with tag `sha-<commit>`, not `latest`.", "earlier-SHA image repository " + facts.repository},
		{steps, "Run `make migrate-status` and record the current version.", "make migrate-status version check"},
		{steps, "Run `make migrate-down` once, then run `make migrate-status` again to verify that the database is clean at the expected previous version.", "make migrate-down single-step instruction and subsequent version check"},
	} {
		if !role.where[role.clause] {
			return fmt.Errorf("README Rolling back: missing procedural clause for %s", role.name)
		}
	}
	return nil
}

func addRollbackSentences(out map[string]bool, n mdast.Node, src []byte) error {
	tokens, err := inlineTokens(n, src)
	if err != nil {
		return err
	}
	var sentence strings.Builder
	flush := func() {
		out[strings.Join(strings.Fields(sentence.String()), " ")] = true
		sentence.Reset()
	}
	for _, tok := range tokens {
		if tok.span {
			sentence.WriteString("`" + tok.value + "`")
			continue
		}
		// A literal backtick in prose cannot stand in for a code span.
		prose := strings.ReplaceAll(tok.value, "`", "\\`")
		start := 0
		for _, end := range sentenceEndRE.FindAllStringIndex(prose, -1) {
			sentence.WriteString(prose[start:end[1]])
			flush()
			start = end[1]
		}
		sentence.WriteString(prose[start:])
	}
	flush()
	return nil
}

func checkRollbackFacts(docs rollbackDocs, deploy rollbackDeploy) error {
	blocks, err := checkRollbackStructure(docs)
	if err != nil {
		return err
	}
	facts, err := readRollbackFacts(deploy)
	if err != nil {
		return err
	}
	return checkRollbackRoles(blocks, []byte(docs.readme), facts)
}

// The examples are templates, not executable scripts. Approve exactly these
// argument forms; in particular no global flags or other shell operations.
func rollbackCommandForms(service string) []string {
	return []string{
		"gcloud run revisions list --service " + service,
		"gcloud run services update-traffic " + service + " --to-revisions=<revision>=100",
	}
}

var rollbackShellSpace = regexp.MustCompile(`[ \t]+`)

func checkRollbackCommands(docs rollbackDocs, deploy rollbackDeploy) error {
	blocks, err := checkRollbackStructure(docs)
	if err != nil {
		return err
	}
	facts, err := readRollbackFacts(deploy)
	if err != nil {
		return err
	}
	forms := rollbackCommandForms(facts.service)
	seen := map[string]bool{}
	for _, block := range blocks {
		err := mdast.Walk(block, func(n mdast.Node, entering bool) (mdast.WalkStatus, error) {
			if !entering {
				return mdast.WalkContinue, nil
			}
			switch n.Kind() {
			case mdast.KindCodeBlock:
				return mdast.WalkStop, fmt.Errorf("README Rolling back: command examples must be fenced")
			case mdast.KindFencedCodeBlock:
				return mdast.WalkSkipChildren, checkRollbackFence(n, []byte(docs.readme), forms, seen)
			default:
				return mdast.WalkContinue, nil
			}
		})
		if err != nil {
			return err
		}
	}
	for _, form := range forms {
		if !seen[form] {
			return fmt.Errorf("README Rolling back: missing command example %q", form)
		}
	}
	return nil
}

func checkRollbackFence(n mdast.Node, src []byte, forms []string, seen map[string]bool) error {
	var script strings.Builder
	for i := 0; i < n.Lines().Len(); i++ {
		seg := n.Lines().At(i)
		line := strings.TrimSuffix(strings.TrimSuffix(string(seg.Value(src)), "\n"), "\r")
		// gcloudLogicalLines inserts a space when joining lines. Only allow a
		// continuation already separated by shell whitespace, so joining
		// cannot turn concatenated shell words into approved arguments.
		if before, continued := strings.CutSuffix(line, `\`); continued {
			if before == strings.TrimRight(before, " \t") || i == n.Lines().Len()-1 {
				return fmt.Errorf("README Rolling back: unapproved command continuation %q", line)
			}
		}
		script.WriteString(line)
		script.WriteByte('\n')
	}
	for _, line := range gcloudLogicalLines(script.String()) {
		form := rollbackShellSpace.ReplaceAllString(strings.Trim(line, " \t"), " ")
		if form == "" {
			continue
		}
		if form != forms[0] && form != forms[1] {
			return fmt.Errorf("README Rolling back: unapproved command %q; allowed forms: %q", line, forms)
		}
		seen[form] = true
	}
	return nil
}

func TestRollbackDocDeclared(t *testing.T) {
	root, _ := moduleRoot(t)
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

	deploy := rollbackDeploy{
		manifests: make(map[string]string),
		ci:        readRepoFile(t, root, ciPath),
		makefile:  readRepoFile(t, root, "Makefile"),
	}
	for _, path := range deployYAMLFiles(t, root) {
		deploy.manifests[path] = readRepoFile(t, root, path)
	}
	t.Run("Facts", func(t *testing.T) { testRollbackFacts(t, docs, deploy) })
	t.Run("Commands", func(t *testing.T) { testRollbackCommands(t, docs, deploy) })
}

func testRollbackCommands(t *testing.T, docs rollbackDocs, deploy rollbackDeploy) {
	t.Helper()
	if err := checkRollbackCommands(docs, deploy); err != nil {
		t.Fatal(err)
	}
	facts, err := readRollbackFacts(deploy)
	if err != nil {
		t.Fatal(err)
	}
	forms := rollbackCommandForms(facts.service)
	list, update := forms[0], forms[1]
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"unknown flag", list, list + " --future-flag", "unapproved command"},
		{"unknown subcommand", list, "gcloud run revisions delete --service " + facts.service, "unapproved command"},
		{"list wrong service", list, "gcloud run revisions list --service other-service", "unapproved command"},
		{"update wrong service", update, "gcloud run services update-traffic other-service --to-revisions=<revision>=100", "unapproved command"},
		{"wrong region", update, update + " --region=europe-west1", "unapproved command"},
		{"no service argument", list, "gcloud run revisions list --service", "unapproved command"},
		{"repeated service argument", list, list + " --service " + facts.service, "unapproved command"},
		{"missing destination", update, "gcloud run services update-traffic " + facts.service, "unapproved command"},
		{"repeated destination", update, update + " --to-revisions=<revision>=100", "unapproved command"},
		{"traffic split", update, strings.TrimSuffix(update, "100") + "50,other=50", "unapproved command"},
		{"partial traffic", update, strings.TrimSuffix(update, "100") + "90", "unapproved command"},
		{"same-line shell operation", list, list + "; echo unexpected", "unapproved command"},
		{"extra fenced shell operation", update, update + "\n```\n\n```sh\necho unexpected", "unapproved command"},
		{"environment override", list, "CLOUDSDK_RUN_REGION=europe-west1 " + list, "unapproved command"},
		{"missing list", list, "", "missing command example \"gcloud run revisions list"},
		{"missing update", update, "", "missing command example \"gcloud run services update-traffic"},
		{"continued line", list, "gcloud run revisions list \\\n  --service " + facts.service, ""},
		{"concatenated words", list, "gcloud run revisions list\\\n--service " + facts.service, "unapproved command continuation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := docs
			changed.readme = replaceRollbackFixture(t, docs.readme, tc.old, tc.replacement)
			err := checkRollbackCommands(changed, deploy)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			assertRollbackError(t, err, tc.want)
		})
	}
}

func testRollbackFacts(t *testing.T, docs rollbackDocs, deploy rollbackDeploy) {
	t.Helper()
	if err := checkRollbackFacts(docs, deploy); err != nil {
		t.Fatal(err)
	}
	facts, err := readRollbackFacts(deploy)
	if err != nil {
		t.Fatal(err)
	}
	const servicePath = "deploy/service.yaml"
	const jobPath = "deploy/migrate-job.yaml"
	for _, tc := range []struct{ name, file, old, replacement, want string }{
		{"service renamed", servicePath, "name: " + facts.service + "\n", "name: renamed-service\n", "traffic recovery service renamed-service"},
		{"job renamed", jobPath, "name: " + facts.job + "\n", "name: renamed-job\n", "pre-deploy migration job renamed-job"},
		{"repository changed", ciPath, "IMAGE: " + facts.repository, "IMAGE: registry.example/previously-unknown", "earlier-SHA image repository registry.example/previously-unknown"},
		{"duplicate deploy IMAGE", ciPath, "      IMAGE: ", "      IMAGE: registry.example/other:sha-${{ github.sha }}\n      IMAGE: ", "must declare IMAGE exactly once, found 2"},
		{"commented deploy IMAGE", ciPath, "      IMAGE: ", "      # IMAGE: ", "must declare IMAGE exactly once, found 0"},
		{"non-scalar IMAGE", ciPath, "IMAGE: " + facts.repository + ":sha-${{ github.sha }}", "IMAGE: [unexpected]", "jobs.deploy.env.IMAGE must be a repository"},
		{"status rule missing", "Makefile", "\nmigrate-status:", "\nold-migrate-status:", "Makefile: migrate-status"},
		{"down rule comment only", "Makefile", "\nmigrate-down:", "\n# migrate-down:", "Makefile: migrate-down"},
		{"service role gone", "README", "open the Cloud Run service `" + facts.service + "`.", "review the notes for `" + facts.service + "`.", "traffic recovery service"},
		{"job role gone", "README", "runs the selected image's `app migrate` before replacing the service.", "is visible in the console.", "pre-deploy migration job"},
		{"image role gone", "README", "Use the earlier image from the repository", "Do not use the earlier image from the repository", "earlier-SHA image repository"},
		{"status role gone", "README", "Run `make migrate-status` and record the current version.", "Documentation exists for `make migrate-status`.", "make migrate-status version check"},
		{"down role gone", "README", "Run `make migrate-down` once,", "Avoid `make migrate-down`,", "make migrate-down single-step"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changedDocs, changedDeploy := docs, deploy
			switch tc.file {
			case "README":
				changedDocs.readme = replaceRollbackFixture(t, docs.readme, tc.old, tc.replacement)
			case "Makefile":
				changedDeploy.makefile = replaceRollbackFixture(t, deploy.makefile, tc.old, tc.replacement)
			case ciPath:
				changedDeploy.ci = replaceRollbackFixture(t, deploy.ci, tc.old, tc.replacement)
			default:
				changedDeploy.manifests = maps.Clone(deploy.manifests)
				changedDeploy.manifests[tc.file] = replaceRollbackFixture(t, deploy.manifests[tc.file], tc.old, tc.replacement)
			}
			assertRollbackError(t, checkRollbackFacts(changedDocs, changedDeploy), tc.want)
		})
	}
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
