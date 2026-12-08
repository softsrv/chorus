package archtest

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	mdast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// The guard reads each input in ONE canonical form and fails, naming the file
// and line, on anything else: a value it cannot read is never guessed at or
// skipped. Each form is the one the tracked files use today.
var (
	// topKeyRE matches a top-level YAML key (no indentation) and the rest of
	// its line.
	topKeyRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]*):(.*)$`)
	// kindValueRE is the one accepted form of a kind value: one space, then a
	// plain word, then nothing (no tag, quote or comment).
	kindValueRE = regexp.MustCompile(`^ ([A-Za-z][A-Za-z0-9]*)$`)
	// metaNameRE matches the name: line of the top-level metadata block (two
	// spaces in); its value must be a plain Cloud Run name.
	metaNameRE  = regexp.MustCompile(`^  name:(.*)$`)
	nameValueRE = regexp.MustCompile(`^ ([a-z]([-a-z0-9]*[a-z0-9])?)$`)
	// saKeyRE matches a serviceAccountName: key at any depth; its value must
	// be a plain runtime service account email, whose domain names the project.
	saKeyRE   = regexp.MustCompile(`^\s*serviceAccountName:(.*)$`)
	saValueRE = regexp.MustCompile(`^ [a-z0-9-]+@([a-z0-9-]+)\.iam\.gserviceaccount\.com$`)
	// regionValueRE is the one accepted form after a --region flag: one space
	// and a literal region, then whitespace or the end of the line.
	regionValueRE = regexp.MustCompile(`^ ([a-z]+-[a-z]+[0-9]+)(?:\s|$)`)
	// gcloudRunRE finds a gcloud run command (jobs or services, any verb).
	gcloudRunRE = regexp.MustCompile(`\bgcloud\s+(?:(?:alpha|beta)\s+)?run\b`)
	// sharedRegionRE finds a region set once for every gcloud run command.
	sharedRegionRE = regexp.MustCompile(`CLOUDSDK_RUN_REGION|run/region`)
	// unitLabelRE finds every mention of a Cloud Run unit label.
	unitLabelRE = regexp.MustCompile(`service_name|job_name`)
)

// readAccessRole is the IAM role the README Logs section must name as the way
// to get read access to the logs.
const readAccessRole = "roles/logging.viewer"

// deployUnit is one Cloud Run Service or Job declared by a tracked deploy yaml.
type deployUnit struct {
	file    string
	kind    string // "Service" or "Job"
	name    string
	project string
}

// label is the Cloud Logging resource label that names the unit.
func (u deployUnit) label() string {
	if u.kind == "Job" {
		return "job_name"
	}
	return "service_name"
}

// resourceType is the Cloud Logging resource type of the unit's logs.
func (u deployUnit) resourceType() string {
	if u.kind == "Job" {
		return "cloud_run_job"
	}
	return "cloud_run_revision"
}

// filter is the exact Logs Explorer filter the README must state for the unit.
func (u deployUnit) filter() string {
	return fmt.Sprintf(`resource.type="%s" AND resource.labels.%s="%s"`, u.resourceType(), u.label(), u.name)
}

// yamlLine is a value read from one line of a deploy yaml.
type yamlLine struct {
	n   int
	raw string
}

// parseDeployUnit reads one deploy yaml with a line scan. It reports ok=false
// with no error for a plain kind other than Service or Job. It fails, naming
// the line, when the kind is missing, repeated or not one plain word, and when
// a Service or Job's top-level metadata.name or serviceAccountName is missing,
// repeated or not in its plain form: a unit never drops out of the scan
// without a failure.
func parseDeployUnit(file, content string) (deployUnit, bool, error) {
	var kinds, names, accounts []yamlLine
	top := ""
	for i, line := range strings.Split(content, "\n") {
		line = strings.TrimRight(line, " \t\r")
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if m := topKeyRE.FindStringSubmatch(line); m != nil {
			top = m[1]
			if top == "kind" {
				kinds = append(kinds, yamlLine{i + 1, m[2]})
			}
			continue
		}
		// Only the top-level metadata block's name counts; a nested metadata
		// block (spec.template.metadata) is indented further and is ignored.
		if m := metaNameRE.FindStringSubmatch(line); m != nil && top == "metadata" {
			names = append(names, yamlLine{i + 1, m[1]})
		}
		if m := saKeyRE.FindStringSubmatch(line); m != nil {
			accounts = append(accounts, yamlLine{i + 1, m[1]})
		}
	}
	if len(kinds) != 1 {
		return deployUnit{}, false, fmt.Errorf("%s: needs exactly one top-level kind: line, found %d, so the unit cannot be classified", file, len(kinds))
	}
	km := kindValueRE.FindStringSubmatch(kinds[0].raw)
	if km == nil {
		return deployUnit{}, false, fmt.Errorf("%s:%d: kind value %q is not one plain word (no tag, quote or comment), so the unit cannot be classified", file, kinds[0].n, strings.TrimSpace(kinds[0].raw))
	}
	kind := km[1]
	if kind != "Service" && kind != "Job" {
		return deployUnit{}, false, nil
	}
	if len(names) != 1 {
		return deployUnit{}, false, fmt.Errorf("%s: %s needs exactly one top-level metadata.name, found %d", file, kind, len(names))
	}
	nm := nameValueRE.FindStringSubmatch(names[0].raw)
	if nm == nil {
		return deployUnit{}, false, fmt.Errorf("%s:%d: metadata.name value %q is not a plain Cloud Run name", file, names[0].n, strings.TrimSpace(names[0].raw))
	}
	if len(accounts) != 1 {
		return deployUnit{}, false, fmt.Errorf("%s: %s %s needs exactly one serviceAccountName naming its project, found %d", file, kind, nm[1], len(accounts))
	}
	am := saValueRE.FindStringSubmatch(accounts[0].raw)
	if am == nil {
		return deployUnit{}, false, fmt.Errorf("%s:%d: serviceAccountName value %q is not a plain <account>@<project>.iam.gserviceaccount.com email", file, accounts[0].n, strings.TrimSpace(accounts[0].raw))
	}
	return deployUnit{file: file, kind: kind, name: nm[1], project: am[1]}, true, nil
}

// collectDeployUnits parses every deploy yaml (keyed by its repo path) in path
// order. It returns the Service and Job units and one problem for each file
// that cannot be read.
func collectDeployUnits(files map[string]string) ([]deployUnit, []string) {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var units []deployUnit
	var problems []string
	for _, p := range paths {
		u, ok, err := parseDeployUnit(p, files[p])
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if ok {
			units = append(units, u)
		}
	}
	return units, problems
}

// liveCode returns the code part of one ci.yml line: "" for a comment line,
// else the line up to a trailing " #" comment. Comments are never evidence.
func liveCode(line string) string {
	code := strings.TrimSpace(line)
	if strings.HasPrefix(code, "#") {
		return ""
	}
	for _, sep := range []string{" #", "\t#"} {
		if j := strings.Index(code, sep); j >= 0 {
			code = code[:j]
		}
	}
	return code
}

// ciRegion returns the region Cloud Run deploys to, read from the live
// `gcloud run` commands of ci.yml themselves. Each such command must carry
// exactly one --region followed by one space and a literal region, and all
// must agree. It fails, naming the line, on a gcloud run command with no
// literal region (a variable, an = form, a quoted value or none), on any
// shared region setting (CLOUDSDK_RUN_REGION or the run/region config) the
// commands could take their region from instead, on zero gcloud run commands
// and on regions that disagree. Comment lines count neither for nor against.
func ciRegion(ci string) (string, error) {
	var regions []string
	for i, line := range strings.Split(ci, "\n") {
		code := liveCode(line)
		if code == "" {
			continue
		}
		at := fmt.Sprintf(".github/workflows/ci.yml:%d", i+1)
		if sharedRegionRE.MatchString(code) {
			return "", fmt.Errorf("%s: a shared region setting lets gcloud run commands take their region from outside their own --region, so the guard cannot prove the region: %s", at, code)
		}
		if !gcloudRunRE.MatchString(code) {
			continue
		}
		flags := strings.Count(code, "--region")
		if flags != 1 {
			return "", fmt.Errorf("%s: gcloud run command needs exactly one --region <literal region>, found %d: %s", at, flags, code)
		}
		rest := code[strings.Index(code, "--region")+len("--region"):]
		m := regionValueRE.FindStringSubmatch(rest)
		if m == nil {
			return "", fmt.Errorf("%s: --region is not followed by one space and a literal region: %s", at, code)
		}
		regions = append(regions, m[1])
	}
	regions = uniqueStrings(regions)
	switch len(regions) {
	case 0:
		return "", fmt.Errorf("ci.yml runs no live gcloud run command, so the deploy region cannot be checked")
	case 1:
		return regions[0], nil
	default:
		return "", fmt.Errorf("ci.yml passes %d different --region values %v; the guard needs one", len(regions), regions)
	}
}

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

// codeBlock is one fenced code block of the Logs section: its trimmed content
// and the byte range of its content in the README.
type codeBlock struct {
	content     string
	start, stop int
}

// logsSection is what a reader sees of the README's "### Logs" section under
// "## Deploying (Cloud Run)": its code spans and its fenced code blocks.
type logsSection struct {
	spans  map[string]bool
	blocks []codeBlock
}

// parseLogsSection parses the README as Markdown and returns the content of
// the one "### Logs" heading under "## Deploying (Cloud Run)", up to the next
// heading of level 3 or less. A heading inside an HTML comment or a code
// block is not a heading, so a hidden section is absent.
func parseLogsSection(src []byte) (logsSection, error) {
	doc := goldmark.New().Parser().Parse(text.NewReader(src))
	var section []mdast.Node
	h2, found, in := "", 0, false
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		if h, ok := n.(*mdast.Heading); ok {
			if h.Level <= 3 {
				in = false
			}
			if h.Level <= 2 {
				h2 = strings.TrimSpace(inlineText(h, src))
			}
			if h.Level == 3 && h2 == "Deploying (Cloud Run)" && strings.TrimSpace(inlineText(h, src)) == "Logs" {
				found++
				in = true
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
	out := logsSection{spans: map[string]bool{}}
	for _, top := range section {
		err := mdast.Walk(top, func(n mdast.Node, entering bool) (mdast.WalkStatus, error) {
			if !entering {
				return mdast.WalkContinue, nil
			}
			switch v := n.(type) {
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
// code block whose whole content is the exact filter; the project, region and
// read-access role must each be a whole code span; and every mention of a
// unit label anywhere in the README must sit inside one of those exact filter
// blocks.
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
	if !sec.spans[readAccessRole] {
		problems = append(problems, fmt.Sprintf("README Logs section does not say how to get read access (IAM role %s on the project, as a code span)", readAccessRole))
	}
	region, err := ciRegion(ciYAML)
	if err != nil {
		problems = append(problems, err.Error())
	} else if !sec.spans[region] {
		problems = append(problems, fmt.Sprintf("README Logs section does not name region %s that ci.yml deploys to", region))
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

// uniqueStrings returns the distinct values of in, in first-seen order.
func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// deployYAMLFiles lists the tracked deploy/*.yaml files as slash paths.
func deployYAMLFiles(t *testing.T, repoRoot string) []string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("git", "-C", repoRoot, "ls-files", "-z", "--", "deploy/*.yaml")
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
	sort.Strings(files)
	return files
}

func readRepoFile(t *testing.T, repoRoot, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("reading %s: %v", rel, err)
	}
	return string(data)
}

const fixtureService = `apiVersion: serving.knative.dev/v1
kind: Service
metadata:
  name: chorus
  annotations:
    run.googleapis.com/ingress: all
spec:
  template:
    metadata:
      name: nested-decoy
      annotations:
        autoscaling.knative.dev/maxScale: "2"
    spec:
      serviceAccountName: cloud-run-deployer@softsrv-206519.iam.gserviceaccount.com
`

const fixtureJob = `apiVersion: run.googleapis.com/v1
kind: Job
metadata:
  name: chorus-migrate
spec:
  template:
    spec:
      template:
        spec:
          serviceAccountName: cloud-run-deployer@softsrv-206519.iam.gserviceaccount.com
`

// fence is a Markdown code fence, kept out of Go raw strings.
const fence = "```"

const fixtureServiceBlock = "Service `chorus`:\n\n" + fence + "\nresource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"chorus\"\n" + fence + "\n\n"

const fixtureJobBlock = "Job `chorus-migrate`:\n\n" + fence + "\nresource.type=\"cloud_run_job\" AND resource.labels.job_name=\"chorus-migrate\"\n" + fence + "\n\n"

const fixtureLogsSection = "## Deploying (Cloud Run)\n\nHow it deploys.\n\n### Logs\n\n" +
	"Logs land in Cloud Logging in project `softsrv-206519` (region `us-central1`).\n\n" +
	"Read access comes from project IAM, for example `roles/logging.viewer`.\n\n" +
	fixtureServiceBlock + fixtureJobBlock +
	"## Review\n\nReview text.\n"

const fixtureCI = "gcloud run jobs replace f --region us-central1\ngcloud run services replace f --region us-central1\n"

const fixtureMain = "package main\n\nfunc main() {\n" +
	"\tif len(os.Args) > 1 {\n\t\tos.Exit(runMigrate(context.Background(), os.LookupEnv, os.Stdout)) //nolint:forbidigo\n\t}\n" +
	"\tcfg := mustLoadConfig()\n" +
	"\tsetupLogger(cfg.AppEnv, os.Stdout)\n}\n"

func fixtureUnits(t *testing.T) []deployUnit {
	t.Helper()
	units, problems := collectDeployUnits(map[string]string{
		"deploy/service.yaml":     fixtureService,
		"deploy/migrate-job.yaml": fixtureJob,
	})
	if len(problems) > 0 || len(units) != 2 {
		t.Fatalf("fixture units = %v, problems %v", units, problems)
	}
	return units
}

// mutate replaces every occurrence of old in s, failing if old is absent so a
// fixture edit cannot silently do nothing.
func mutate(t *testing.T, s, from, to string) string {
	t.Helper()
	if !strings.Contains(s, from) {
		t.Fatalf("fixture has no %q to mutate", from)
	}
	return strings.ReplaceAll(s, from, to)
}

// hasProblem reports whether one of problems contains want.
func hasProblem(problems []string, want string) bool {
	for _, p := range problems {
		if strings.Contains(p, want) {
			return true
		}
	}
	return false
}

func TestLogPlaceDeclared(t *testing.T) {
	root, _ := moduleRoot(t)

	contents := map[string]string{}
	for _, rel := range deployYAMLFiles(t, root) {
		contents[rel] = readRepoFile(t, root, rel)
	}
	units, problems := collectDeployUnits(contents)
	problems = append(problems, checkLogPlace(units,
		readRepoFile(t, root, ".github/workflows/ci.yml"),
		readRepoFile(t, root, "README.md"),
		readRepoFile(t, root, "cmd/app/main.go"))...)
	if len(problems) > 0 {
		t.Errorf("the README Logs section is out of date with the deploy units, ci.yml or the loggers:\n%s", strings.Join(problems, "\n"))
	}

	t.Run("ParsesFixtureUnits", func(t *testing.T) {
		units := fixtureUnits(t)
		want := map[string]string{"Service": "chorus", "Job": "chorus-migrate"}
		for _, u := range units {
			if want[u.kind] != u.name {
				t.Errorf("unit %s %q: want name %q", u.kind, u.name, want[u.kind])
			}
			if u.project != "softsrv-206519" {
				t.Errorf("unit %s project = %q, want softsrv-206519", u.name, u.project)
			}
		}
	})

	t.Run("CheckerFixtures", func(t *testing.T) {
		units := fixtureUnits(t)
		const svcFilter = `resource.type="cloud_run_revision" AND resource.labels.service_name="chorus"`
		const outside = "is mentioned outside an exact declared filter block"
		const badRegion = "--region is not followed by one space and a literal region"
		tests := []struct {
			name    string
			units   []deployUnit
			ci      string
			readme  string
			mainGo  string
			problem string // substring of the expected problem; "" for none
		}{
			{"good declaration passes", units, fixtureCI, fixtureLogsSection, fixtureMain, ""},
			{"missing job filter fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, fixtureJobBlock, ""),
				fixtureMain, "lacks a fenced code block holding exactly the filter for Job chorus-migrate"},
			{"missing project fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "softsrv-206519", "softsrv-000000"),
				fixtureMain, "does not name project softsrv-206519"},
			{"zero units fails", nil, fixtureCI, fixtureLogsSection, fixtureMain, "no Cloud Run Service or Job deploy unit found"},
			{"missing logs section fails", units, fixtureCI, "## Deploying (Cloud Run)\n\nNo logs here.\n", fixtureMain, "no visible \"### Logs\" heading"},

			// Filters: the whole fenced block must be exactly the filter.
			{"fenced filter with a second-line predicate fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, svcFilter+"\n", svcFilter+"\nAND resource.labels.revision_name=\"chorus-00001-abc\"\n"),
				fixtureMain, "lacks a fenced code block holding exactly the filter for Service chorus"},
			{"fenced filter with a same-line predicate fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, svcFilter+"\n", svcFilter+" AND resource.labels.revision_name=\"chorus-00001-abc\"\n"),
				fixtureMain, "lacks a fenced code block holding exactly the filter for Service chorus"},
			{"filter only as an inline code span fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, fixtureServiceBlock, "Service `chorus`: `"+svcFilter+"`\n\n"),
				fixtureMain, "lacks a fenced code block holding exactly the filter for Service chorus"},
			{"filter only in prose fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, fixtureServiceBlock, "Service `chorus`: "+svcFilter+"\n\n"),
				fixtureMain, "lacks a fenced code block holding exactly the filter for Service chorus"},
			{"filter block with surrounding blank lines passes", units, fixtureCI,
				mutate(t, fixtureLogsSection, fence+"\n"+svcFilter+"\n", fence+"\n\n"+svcFilter+"\n\n"),
				fixtureMain, ""},

			// Section visibility: the heading must be a real heading under Deploying.
			{"section inside an HTML comment fails", units, fixtureCI,
				mutate(t, mutate(t, fixtureLogsSection, "### Logs", "<!--\n### Logs"), "## Review", "-->\n\n## Review"),
				fixtureMain, "no visible \"### Logs\" heading"},
			{"section inside a code block fails", units, fixtureCI,
				mutate(t, mutate(t, fixtureLogsSection, "### Logs\n", "~~~\n### Logs\n"), "## Review", "~~~\n\n## Review"),
				fixtureMain, "no visible \"### Logs\" heading"},
			{"section under another chapter fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "### Logs", "## Elsewhere\n\n### Logs"),
				fixtureMain, "no visible \"### Logs\" heading"},
			{"two logs sections fail", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "### Logs\n\nMore.\n\n## Review"),
				fixtureMain, "2 \"### Logs\" headings"},
			{"read access removed fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "Read access comes from project IAM, for example `roles/logging.viewer`.\n\n", ""),
				fixtureMain, "does not say how to get read access"},

			// Region: every --region flag must carry the literal region.
			{"region differs from ci fails", units,
				mutate(t, fixtureCI, "--region us-central1", "--region europe-west1"),
				fixtureLogsSection, fixtureMain, "does not name region europe-west1"},
			{"region absent from README fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "us-central1", "elsewhere"),
				fixtureMain, "does not name region us-central1"},
			{"two regions in ci fail", units,
				fixtureCI + "gcloud run jobs execute j --region europe-west1 --wait\n",
				fixtureLogsSection, fixtureMain, "2 different --region values"},
			{"region flag with trailing flags passes", units,
				fixtureCI + "gcloud run jobs execute j --region us-central1 --wait\n",
				fixtureLogsSection, fixtureMain, ""},
			// Comments are never evidence, neither for nor against.
			{"retired commented command with a different region is ignored", units,
				fixtureCI + "# gcloud run services replace f --region europe-west1\n",
				fixtureLogsSection, fixtureMain, ""},
			{"retired commented region cannot certify live commands using CLOUDSDK_RUN_REGION", units,
				"env:\n  CLOUDSDK_RUN_REGION: europe-west1\n" +
					"# gcloud run services replace f --region us-central1\n" +
					"gcloud run jobs replace f\ngcloud run services replace f\n",
				fixtureLogsSection, fixtureMain, "ci.yml:2: a shared region setting"},
			{"retired commented region cannot certify live commands with no region", units,
				"# gcloud run services replace f --region us-central1\ngcloud run services replace f\n",
				fixtureLogsSection, fixtureMain, "ci.yml:2: gcloud run command needs exactly one --region <literal region>, found 0"},
			{"region only in a trailing comment fails", units,
				"gcloud run services replace f # --region us-central1\n",
				fixtureLogsSection, fixtureMain, "ci.yml:1: gcloud run command needs exactly one --region <literal region>, found 0"},
			{"run/region config fails", units,
				"gcloud config set run/region europe-west1\n" + fixtureCI,
				fixtureLogsSection, fixtureMain, "ci.yml:1: a shared region setting"},
			{"exported CLOUDSDK_RUN_REGION fails", units,
				fixtureCI + "export CLOUDSDK_RUN_REGION=us-central1\n",
				fixtureLogsSection, fixtureMain, "ci.yml:3: a shared region setting"},
			{"two --region flags on one command fail", units,
				"gcloud run services replace f --region us-central1 --region europe-west1\n",
				fixtureLogsSection, fixtureMain, "found 2"},
			{"live deploy command with no region fails", units,
				fixtureCI + "gcloud run deploy chorus --image x\n",
				fixtureLogsSection, fixtureMain, "ci.yml:3: gcloud run command needs exactly one --region"},
			{"beta gcloud run command with no region fails", units,
				fixtureCI + "gcloud beta run services replace f\n",
				fixtureLogsSection, fixtureMain, "ci.yml:3: gcloud run command needs exactly one --region"},
			{"--region on a non-run gcloud command is not evidence", units,
				"gcloud artifacts repositories list --region us-central1\n",
				fixtureLogsSection, fixtureMain, "runs no live gcloud run command"},
			{"no gcloud run command in ci fails", units, "echo deploy\n",
				fixtureLogsSection, fixtureMain, "runs no live gcloud run command"},
		}
		for _, form := range []string{
			`--region "$SERVICE_REGION"`,
			`--region $SERVICE_REGION`,
			`--region ${{ env.REGION }}`,
			`--region "us-central1"`,
			`--region 'us-central1'`,
			`--region=us-central1`,
			`--region  us-central1`,
			`--region`,
		} {
			tests = append(tests, struct {
				name    string
				units   []deployUnit
				ci      string
				readme  string
				mainGo  string
				problem string
			}{"unreadable region form " + form + " fails", units,
				"gcloud run jobs replace f --region us-central1\ngcloud run services replace f " + form + "\n",
				fixtureLogsSection, fixtureMain, badRegion})
		}
		// Stale names: any mention of a unit label outside an exact filter
		// block fails, in any spacing, quoting or place in the README.
		for _, form := range []string{
			"resource.labels.service_name = chorus-old",
			"resource.labels.service_name=\"chorus-old\"",
			"resource.labels.service_name : 'chorus-old'",
			"resource.labels.job_name=\"chorus\"",
			"job_name=chorus-old-migrate",
		} {
			for where, doc := range map[string]string{
				"code span": mutate(t, fixtureLogsSection, "## Review", "Old: `"+form+"`\n\n## Review"),
				"prose":     mutate(t, fixtureLogsSection, "## Review", "Old: "+form+"\n\n## Review"),
				"block":     mutate(t, fixtureLogsSection, "## Review", fence+"\n"+form+"\n"+fence+"\n\n## Review"),
				"elsewhere": fixtureLogsSection + "\nSee " + form + ".\n",
			} {
				tests = append(tests, struct {
					name    string
					units   []deployUnit
					ci      string
					readme  string
					mainGo  string
					problem string
				}{"stale " + form + " in " + where + " fails", units, fixtureCI, doc, fixtureMain, outside})
			}
		}
		tests = append(tests, []struct {
			name    string
			units   []deployUnit
			ci      string
			readme  string
			mainGo  string
			problem string
		}{
			{"server logger to stderr fails", units, fixtureCI, fixtureLogsSection,
				mutate(t, fixtureMain, "setupLogger(cfg.AppEnv, os.Stdout)", "setupLogger(cfg.AppEnv, os.Stderr)"),
				"where setupLogger(cfg.AppEnv, os.Stdout) is required"},
			{"migrate logger to stderr fails", units, fixtureCI, fixtureLogsSection,
				mutate(t, fixtureMain, "os.LookupEnv, os.Stdout)", "os.LookupEnv, os.Stderr)"),
				"where runMigrate(..., os.Stdout) is required"},
			{"stdout call only in a line comment fails", units, fixtureCI, fixtureLogsSection,
				mutate(t, fixtureMain, "\tsetupLogger(cfg.AppEnv, os.Stdout)\n", "\t// setupLogger(cfg.AppEnv, os.Stdout)\n\tsetupLogger(cfg.AppEnv, os.Stderr)\n"),
				"where setupLogger(cfg.AppEnv, os.Stdout) is required"},
			{"server stdout call only in a block comment fails", units, fixtureCI, fixtureLogsSection,
				mutate(t, fixtureMain, "\tsetupLogger(cfg.AppEnv, os.Stdout)\n", "\t/* setupLogger(cfg.AppEnv, os.Stdout) */\n\tsetupLogger(cfg.AppEnv, os.Stderr)\n"),
				"where setupLogger(cfg.AppEnv, os.Stdout) is required"},
			{"migrate stdout call only in a block comment fails", units, fixtureCI, fixtureLogsSection,
				mutate(t, fixtureMain, "os.Exit(runMigrate(context.Background(), os.LookupEnv, os.Stdout))",
					"/* os.Exit(runMigrate(context.Background(), os.LookupEnv, os.Stdout)) */ os.Exit(runMigrate(context.Background(), os.LookupEnv, os.Stderr))"),
				"where runMigrate(..., os.Stdout) is required"},
			{"server logger call removed fails", units, fixtureCI, fixtureLogsSection,
				mutate(t, fixtureMain, "\tsetupLogger(cfg.AppEnv, os.Stdout)\n", "\t_ = cfg\n"),
				"no live call setupLogger(cfg.AppEnv, os.Stdout)"},
			{"unparsable main.go fails", units, fixtureCI, fixtureLogsSection, "setupLogger(cfg.AppEnv, os.Stdout)\n",
				"does not parse"},
		}...)
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				problems := checkLogPlace(tc.units, tc.ci, tc.readme, tc.mainGo)
				if tc.problem == "" {
					if len(problems) > 0 {
						t.Errorf("want no problems, got:\n%s", strings.Join(problems, "\n"))
					}
					return
				}
				if !hasProblem(problems, tc.problem) {
					t.Errorf("no problem contains %q; got %q", tc.problem, problems)
				}
			})
		}
	})

	t.Run("UnreadableUnitFails", func(t *testing.T) {
		const sa = "serviceAccountName: cloud-run-deployer@softsrv-206519.iam.gserviceaccount.com"
		tests := []struct {
			name    string
			file    string
			content string
			problem string
		}{
			{"no metadata name", "deploy/service.yaml", mutate(t, fixtureService, "metadata:\n  name: chorus\n", "metadata:\n"), "exactly one top-level metadata.name, found 0"},
			{"no project", "deploy/migrate-job.yaml", mutate(t, fixtureJob, sa, "serviceAccountName: none"), "deploy/migrate-job.yaml:10: serviceAccountName value \"none\""},
			{"no service account", "deploy/migrate-job.yaml", mutate(t, fixtureJob, sa, "timeoutSeconds: 600"), "exactly one serviceAccountName"},
			{"two service accounts", "deploy/migrate-job.yaml", mutate(t, fixtureJob, sa, sa+"\n          "+sa), "exactly one serviceAccountName"},
			{"no kind", "deploy/service.yaml", mutate(t, fixtureService, "kind: Service\n", ""), "exactly one top-level kind: line, found 0"},
			{"two kinds", "deploy/service.yaml", mutate(t, fixtureService, "kind: Service\n", "kind: Service\nkind: Job\n"), "exactly one top-level kind: line, found 2"},
			{"quoted name", "deploy/service.yaml", mutate(t, fixtureService, "  name: chorus\n", "  name: \"chorus\"\n"), "deploy/service.yaml:4: metadata.name value"},
			{"quoted account", "deploy/service.yaml", mutate(t, fixtureService, sa, `serviceAccountName: "cloud-run-deployer@softsrv-206519.iam.gserviceaccount.com"`), "serviceAccountName value"},
		}
		for _, kind := range []string{
			`!!str 'Job'`, `!!str Job`, `'Job'`, `"Job"`, `Job # the migrator`, `&k Job`, `Job Extra`, `""`, ``,
		} {
			tests = append(tests, struct {
				name    string
				file    string
				content string
				problem string
			}{"kind " + kind, "deploy/migrate-job.yaml", mutate(t, fixtureJob, "kind: Job", "kind: "+kind), "deploy/migrate-job.yaml:2: kind value"})
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				units, problems := collectDeployUnits(map[string]string{tc.file: tc.content})
				if len(units) != 0 {
					t.Errorf("unreadable unit was kept: %v", units)
				}
				if len(problems) != 1 || !strings.Contains(problems[0], tc.problem) {
					t.Errorf("problems = %q, want one containing %q", problems, tc.problem)
				}
			})
		}
		t.Run("tagged job kind with no README entry fails the guard", func(t *testing.T) {
			extra := mutate(t, mutate(t, fixtureJob, "kind: Job", `kind: !!str 'Job'`), "  name: chorus-migrate\n", "  name: chorus-backfill\n")
			units, problems := collectDeployUnits(map[string]string{
				"deploy/service.yaml":     fixtureService,
				"deploy/migrate-job.yaml": fixtureJob,
				"deploy/backfill.yaml":    extra,
			})
			problems = append(problems, checkLogPlace(units, fixtureCI, fixtureLogsSection, fixtureMain)...)
			if !hasProblem(problems, "deploy/backfill.yaml:2: kind value \"!!str 'Job'\"") {
				t.Errorf("tagged Job kind escaped the guard; problems %q", problems)
			}
		})
		t.Run("other plain kinds are skipped", func(t *testing.T) {
			units, problems := collectDeployUnits(map[string]string{"deploy/config.yaml": "kind: ConfigMap\nmetadata:\n  name: x\n"})
			if len(units) != 0 || len(problems) != 0 {
				t.Errorf("units %v problems %q, want none", units, problems)
			}
		})
	})
}
