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
	"gopkg.in/yaml.v3"
)

// The guard reads the deploy files and main.go in ONE canonical form each and
// fails, naming the file and line, on anything else: a value it cannot read is
// never guessed at or skipped. Each form is the one the tracked files use
// today. ci.yml is decoded as YAML (see ciDeployRegion).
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
	// regionOwnerRE is the one accepted form of the DEPLOY_REGION value.
	regionOwnerRE = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	// gcloudWordRE finds each gcloud command in a run script.
	gcloudWordRE = regexp.MustCompile(`\bgcloud\b`)
	// certWordRE is the one accepted form of a word of a gcloud line: plain
	// characters, or one double-quoted word whose only expansion is a
	// parameter (no command substitution, backtick, comment or operator).
	certWordRE = regexp.MustCompile(`^([A-Za-z0-9_./:=@%+,-]+|"[A-Za-z0-9_./:=@%+,${}-]*")$`)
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

// ciPath is the workflow whose deploy job owns the Cloud Run region.
const ciPath = ".github/workflows/ci.yml"

// regionFlag is the one form a gcloud command in a ci.yml run step may give
// its region in: the flag word, then the value of the single DEPLOY_REGION
// declaration as one double-quoted word.
const (
	regionFlagWord  = "--region"
	regionFlagValue = `"$DEPLOY_REGION"`
	regionFlag      = regionFlagWord + " " + regionFlagValue
)

// ciOwnerPath is the one place DEPLOY_REGION may be declared: the deploy
// job's env, which every step of that job (migrate and service) reads.
// ciDeployStepsPath is the steps list of that job; only its steps see it.
const (
	ciOwnerPath       = "jobs.deploy.env"
	ciDeployStepsPath = "jobs.deploy.steps"
)

// ciYAMLDepthLimit bounds the walk of the decoded ci.yml (aliases included);
// a deeper document fails rather than being half read.
const ciYAMLDepthLimit = 64

// ciRunStep is the decoded script of one step-level run key: the ci.yml line
// of that key, the step's name and its key path in the workflow.
type ciRunStep struct {
	line   int
	name   string
	path   string
	script string
}

// ciOwner is one DEPLOY_REGION declaration: its value, the ci.yml line of its
// key and the key path of the mapping that holds it.
type ciOwner struct {
	value *yaml.Node
	line  int
	path  string
}

// ciWalk collects, from the decoded ci.yml, the DEPLOY_REGION declarations
// and the step-level run scripts, failing on anything it cannot read.
type ciWalk struct {
	owners []ciOwner
	runs   []ciRunStep
}

// joinKeyPath appends one mapping key to a dotted key path.
func joinKeyPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// ciContext says what a node is to the walk: a sequence under a steps key,
// or an item of such a sequence (a step), or neither.
type ciContext int

const (
	ciOther ciContext = iota
	ciStepsSeq
	ciStepItem
)

func (w *ciWalk) walk(n *yaml.Node, depth int, ctx ciContext, path string) error {
	if depth > ciYAMLDepthLimit {
		return fmt.Errorf("%s:%d: YAML nests deeper than %d levels, so the guard cannot read it in full", ciPath, n.Line, ciYAMLDepthLimit)
	}
	switch n.Kind {
	case yaml.AliasNode:
		return w.walk(n.Alias, depth+1, ctx, path)
	case yaml.DocumentNode:
		for _, c := range n.Content {
			if err := w.walk(c, depth+1, ciOther, ""); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		item := ciOther
		if ctx == ciStepsSeq {
			item = ciStepItem
		}
		for i, c := range n.Content {
			if err := w.walk(c, depth+1, item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		name := ""
		if ctx == ciStepItem {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == "name" {
					name = n.Content[i+1].Value
				}
			}
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			switch {
			case k.Value == "DEPLOY_REGION":
				w.owners = append(w.owners, ciOwner{value: v, line: k.Line, path: path})
			case strings.Contains(strings.ToLower(k.Value), "region"):
				return fmt.Errorf("%s:%d: key %s names a region other than the one DEPLOY_REGION declaration, so the guard cannot prove where Cloud Run deploys", ciPath, k.Line, k.Value)
			case k.Value == "shell" && (v.Kind != yaml.ScalarNode || v.Value != "bash"):
				return fmt.Errorf("%s:%d: shell %q: the guard certifies run scripts as bash only", ciPath, k.Line, v.Value)
			}
			if ctx == ciStepItem && k.Value == "run" {
				if v.Kind != yaml.ScalarNode {
					return fmt.Errorf("%s:%d: run value is not a scalar, so its commands cannot be read", ciPath, k.Line)
				}
				w.runs = append(w.runs, ciRunStep{line: k.Line, name: name, path: path, script: v.Value})
			}
			child := ciOther
			if k.Value == "steps" {
				child = ciStepsSeq
			}
			if err := w.walk(v, depth+1, child, joinKeyPath(path, k.Value)); err != nil {
				return err
			}
		}
	}
	return nil
}

// logicalLines splits a run script into the lines bash reads, joining a line
// that ends in a backslash with the next, and returns each with the script
// line (1-based) it starts on.
func logicalLines(script string) ([]string, []int) {
	var lines []string
	var starts []int
	cur, start := "", 0
	for i, raw := range strings.Split(script, "\n") {
		if cur == "" {
			start = i + 1
		}
		if strings.HasSuffix(raw, "\\") {
			cur += strings.TrimSuffix(raw, "\\") + " "
			continue
		}
		lines = append(lines, cur+raw)
		starts = append(starts, start)
		cur = ""
	}
	if cur != "" {
		lines = append(lines, cur)
		starts = append(starts, start)
	}
	return lines, starts
}

// checkRunStep certifies one run script and returns how many gcloud commands
// it runs. A logical line holding the word gcloud must be one simple command:
// gcloud first, then only plain words or double-quoted words without command
// substitution, so no comment, operator, redirection, substitution or
// unquoted expansion can change what runs. Its one region argument must be
// exactly regionFlag. Any other line must not mention --region or
// DEPLOY_REGION at all (comments included), so nothing outside a certified
// gcloud invocation is read as, or can reassign, the region.
func checkRunStep(r ciRunStep) (int, error) {
	lines, starts := logicalLines(r.script)
	commands := 0
	for i, line := range lines {
		where := fmt.Sprintf("%s:%d: step %q, script line %d", ciPath, r.line, r.name, starts[i])
		if !gcloudWordRE.MatchString(line) {
			if strings.Contains(line, regionFlagWord) || strings.Contains(line, "DEPLOY_REGION") {
				return 0, fmt.Errorf("%s names --region or DEPLOY_REGION outside a gcloud command, which the guard cannot certify: %s", where, strings.TrimSpace(line))
			}
			continue
		}
		words := strings.Fields(line)
		certified := len(words) > 0 && words[0] == "gcloud"
		for _, w := range words {
			certified = certified && certWordRE.MatchString(w)
		}
		if !certified {
			return 0, fmt.Errorf("%s: gcloud line cannot be certified: it must be one plain gcloud command of plain or double-quoted words (no comment, operator, redirection, substitution or unquoted expansion): %s", where, strings.TrimSpace(line))
		}
		flags, values := 0, 0
		for j, w := range words {
			if strings.Contains(w, regionFlagWord) {
				flags++
				if w == regionFlagWord && j+1 < len(words) && words[j+1] == regionFlagValue {
					values++
				}
			}
		}
		if flags != 1 || values != 1 || strings.Count(line, "DEPLOY_REGION") != 1 {
			return 0, fmt.Errorf("%s: gcloud command must pass %s exactly once and no other --region: %s", where, regionFlag, strings.TrimSpace(line))
		}
		commands++
	}
	return commands, nil
}

// ciDeployRegion decodes ci.yml with a YAML parser and returns the Cloud Run
// region its deploy job declares as DEPLOY_REGION. It fails when the file
// does not parse; when DEPLOY_REGION is declared other than exactly once, or
// anywhere but jobs.deploy.env, or is not a plain literal region; when any
// other key names a region or a shell other than bash is set; when a
// step-level run value is not a scalar; when a run script fails checkRunStep;
// when a gcloud command runs in a step outside the deploy job, which does not
// see DEPLOY_REGION; and when no run step runs gcloud. Comments are not part
// of the decoded YAML, and folded or literal scripts are read as the strings
// the shell runs.
func ciDeployRegion(ci string) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(ci), &doc); err != nil {
		return "", fmt.Errorf("%s does not parse as YAML: %v", ciPath, err)
	}
	var w ciWalk
	if err := w.walk(&doc, 0, ciOther, ""); err != nil {
		return "", err
	}
	if len(w.owners) != 1 {
		return "", fmt.Errorf("%s declares DEPLOY_REGION %d times; it must be declared exactly once, at %s.DEPLOY_REGION", ciPath, len(w.owners), ciOwnerPath)
	}
	owner := w.owners[0]
	if owner.path != ciOwnerPath {
		return "", fmt.Errorf("%s:%d: DEPLOY_REGION is declared at %s.DEPLOY_REGION; it must be at %s.DEPLOY_REGION, which every deploy step reads", ciPath, owner.line, owner.path, ciOwnerPath)
	}
	v := owner.value
	if v.Kind != yaml.ScalarNode || v.Style != 0 || !regionOwnerRE.MatchString(v.Value) {
		return "", fmt.Errorf("%s:%d: DEPLOY_REGION value %q is not a plain literal region", ciPath, owner.line, v.Value)
	}
	commands := 0
	for _, r := range w.runs {
		n, err := checkRunStep(r)
		if err != nil {
			return "", err
		}
		if n > 0 && !strings.HasPrefix(r.path, ciDeployStepsPath+"[") {
			return "", fmt.Errorf("%s:%d: step %q at %s runs gcloud outside the deploy job, where DEPLOY_REGION is not set", ciPath, r.line, r.name, r.path)
		}
		commands += n
	}
	if commands == 0 {
		return "", fmt.Errorf("%s runs no gcloud command, so the deploy region cannot be checked", ciPath)
	}
	return v.Value, nil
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
	region, err := ciDeployRegion(ciYAML)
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

// fixtureDeployStep is the service deploy step of fixtureCI; region fixtures
// replace it.
const fixtureDeployStep = "      - name: Deploy to Cloud Run\n" +
	"        run: gcloud run services replace f --region \"$DEPLOY_REGION\"\n"

// fixtureCI has the live shape of ci.yml: a workflow-level defaults.run
// settings mapping, the deploy job's one DEPLOY_REGION and run steps whose
// gcloud commands all pass --region "$DEPLOY_REGION".
const fixtureCI = "defaults:\n  run:\n    shell: bash\n\njobs:\n  deploy:\n" +
	"    env:\n      IMAGE: us-central1-docker.pkg.dev/p/r/i:sha\n      DEPLOY_REGION: us-central1\n" +
	"    steps:\n      - uses: actions/checkout@v7\n" +
	"      - name: Migrate the database\n        run: |\n" +
	"          gcloud run jobs replace f --region \"$DEPLOY_REGION\"\n" +
	"          gcloud run jobs execute chorus-migrate --region \"$DEPLOY_REGION\" --wait\n" +
	fixtureDeployStep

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
		const badFlag = `gcloud command must pass --region "$DEPLOY_REGION" exactly once and no other --region`
		deployStep := func(step string) string {
			return mutate(t, fixtureCI, fixtureDeployStep, "      - name: Deploy to Cloud Run\n"+step)
		}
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

			// Region: ci.yml is decoded as YAML; DEPLOY_REGION is the one owner and
			// every gcloud command in a run step must pass it.
			{"region differs from the DEPLOY_REGION owner fails", units,
				mutate(t, fixtureCI, "DEPLOY_REGION: us-central1", "DEPLOY_REGION: europe-west1"),
				fixtureLogsSection, fixtureMain, "does not name region europe-west1"},
			{"region absent from README fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "us-central1", "elsewhere"),
				fixtureMain, "does not name region us-central1"},
			{"job-level defaults.run settings mapping passes", units,
				mutate(t, fixtureCI, "  deploy:\n", "  deploy:\n    defaults:\n      run:\n        shell: bash\n"),
				fixtureLogsSection, fixtureMain, ""},
			{"folded command across YAML lines passes", units,
				deployStep("        run: >-\n          gcloud\n          run services replace f --region \"$DEPLOY_REGION\"\n"),
				fixtureLogsSection, fixtureMain, ""},
			{"backslash-continued literal command passes", units,
				deployStep("        run: |\n          gcloud run services replace f \\\n            --region \"$DEPLOY_REGION\"\n"),
				fixtureLogsSection, fixtureMain, ""},
			{"YAML comments are not evidence", units,
				mutate(t, mutate(t, fixtureCI, "      DEPLOY_REGION: us-central1\n", "      # DEPLOY_REGION: europe-west1\n      DEPLOY_REGION: us-central1\n"),
					fixtureDeployStep, "      # - run: gcloud run services replace f --region europe-west1\n"+fixtureDeployStep),
				fixtureLogsSection, fixtureMain, ""},
			{"folded command with another region fails", units,
				deployStep("        run: >-\n          gcloud\n          run services replace f --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, badFlag},
			{"backslash-continued literal command with another region fails", units,
				deployStep("        run: |\n          gcloud run services replace f \\\n            --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, badFlag},
			{"service step with a literal other region fails", units,
				deployStep("        run: gcloud run services replace f --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, badFlag},
			{"gcloud command with no region fails", units,
				deployStep("        run: gcloud run services replace f\n"),
				fixtureLogsSection, fixtureMain, badFlag},
			{"gcloud alone on one literal line fails", units,
				deployStep("        run: |\n          gcloud\n          run services replace f --region \"$DEPLOY_REGION\"\n"),
				fixtureLogsSection, fixtureMain, badFlag},
			{"second gcloud command after a semicolon with no region fails", units,
				deployStep("        run: gcloud run services replace f --region \"$DEPLOY_REGION\"; gcloud run jobs execute j\n"),
				fixtureLogsSection, fixtureMain, "gcloud line cannot be certified"},
			{"two region flags on one command fail", units,
				deployStep("        run: gcloud run services replace f --region \"$DEPLOY_REGION\" --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, badFlag},
			{"shell comment naming --region in a script fails", units,
				mutate(t, fixtureCI, "          gcloud run jobs replace f", "          # was: --region europe-west1\n          gcloud run jobs replace f"),
				fixtureLogsSection, fixtureMain, `step "Migrate the database", script line 1 names --region or DEPLOY_REGION outside a gcloud command`},
			{"script reassigning DEPLOY_REGION fails", units,
				mutate(t, fixtureCI, "          gcloud run jobs replace f", "          DEPLOY_REGION=europe-west1\n          gcloud run jobs replace f"),
				fixtureLogsSection, fixtureMain, "names --region or DEPLOY_REGION outside a gcloud command"},
			{"script exporting DEPLOY_REGION to GITHUB_ENV fails", units,
				mutate(t, fixtureCI, "          gcloud run jobs replace f", "          echo DEPLOY_REGION=europe-west1 >> \"$GITHUB_ENV\"\n          gcloud run jobs replace f"),
				fixtureLogsSection, fixtureMain, "names --region or DEPLOY_REGION outside a gcloud command"},
			{"region flag only in a trailing shell comment fails", units,
				deployStep("        run: |\n          gcloud run services replace f # --region \"$DEPLOY_REGION\"\n"),
				fixtureLogsSection, fixtureMain, `step "Deploy to Cloud Run", script line 1: gcloud line cannot be certified`},
			{"region flag only in a comment on a continuation line fails", units,
				deployStep("        run: |\n          gcloud run services replace f \\\n            # --region \"$DEPLOY_REGION\"\n"),
				fixtureLogsSection, fixtureMain, `step "Deploy to Cloud Run", script line 1: gcloud line cannot be certified`},
			{"region flag in the = form fails", units,
				deployStep("        run: gcloud run services replace f --region=europe-west1\n"),
				fixtureLogsSection, fixtureMain, badFlag},
			{"region flag with a quoted literal value fails", units,
				deployStep("        run: gcloud run services replace f --region \"europe-west1\"\n"),
				fixtureLogsSection, fixtureMain, badFlag},
			{"second DEPLOY_REGION at step level fails", units,
				deployStep("        env:\n          DEPLOY_REGION: europe-west1\n        run: gcloud run services replace f --region \"$DEPLOY_REGION\"\n"),
				fixtureLogsSection, fixtureMain, "declares DEPLOY_REGION 2 times"},
			{"owner moved into the service step env fails", units,
				mutate(t, deployStep("        env:\n          DEPLOY_REGION: us-central1\n        run: gcloud run services replace f --region \"$DEPLOY_REGION\"\n"),
					"    env:\n      IMAGE: us-central1-docker.pkg.dev/p/r/i:sha\n      DEPLOY_REGION: us-central1\n",
					"    env:\n      IMAGE: us-central1-docker.pkg.dev/p/r/i:sha\n"),
				fixtureLogsSection, fixtureMain, "DEPLOY_REGION is declared at jobs.deploy.steps[2].env.DEPLOY_REGION; it must be at jobs.deploy.env.DEPLOY_REGION"},
			{"owner moved to the workflow env fails", units,
				"env:\n  DEPLOY_REGION: us-central1\n" + mutate(t, fixtureCI, "      DEPLOY_REGION: us-central1\n", ""),
				fixtureLogsSection, fixtureMain, "DEPLOY_REGION is declared at env.DEPLOY_REGION"},
			{"owner moved to another job's env fails", units,
				mutate(t, mutate(t, fixtureCI, "      DEPLOY_REGION: us-central1\n", ""), "jobs:\n", "jobs:\n  other:\n    env:\n      DEPLOY_REGION: us-central1\n"),
				fixtureLogsSection, fixtureMain, "DEPLOY_REGION is declared at jobs.other.env.DEPLOY_REGION"},
			{"gcloud in a job that does not see the owner fails", units,
				mutate(t, fixtureCI, "jobs:\n", "jobs:\n  other:\n    steps:\n      - name: Stray\n        run: gcloud run services replace f --region \"$DEPLOY_REGION\"\n"),
				fixtureLogsSection, fixtureMain, `step "Stray" at jobs.other.steps[0] runs gcloud outside the deploy job`},
			{"non-bash step shell fails", units,
				deployStep("        shell: pwsh\n        run: gcloud run services replace f --region \"$DEPLOY_REGION\"\n"),
				fixtureLogsSection, fixtureMain, `shell "pwsh": the guard certifies run scripts as bash only`},
			{"non-bash default shell fails", units,
				mutate(t, fixtureCI, "    shell: bash\n", "    shell: sh\n"),
				fixtureLogsSection, fixtureMain, `shell "sh"`},
			{"missing DEPLOY_REGION fails", units,
				mutate(t, fixtureCI, "      DEPLOY_REGION: us-central1\n", ""),
				fixtureLogsSection, fixtureMain, "declares DEPLOY_REGION 0 times"},
			{"expression DEPLOY_REGION value fails", units,
				mutate(t, fixtureCI, "DEPLOY_REGION: us-central1", "DEPLOY_REGION: ${{ vars.REGION }}"),
				fixtureLogsSection, fixtureMain, "is not a plain literal region"},
			{"quoted DEPLOY_REGION value fails", units,
				mutate(t, fixtureCI, "DEPLOY_REGION: us-central1", `DEPLOY_REGION: "us-central1"`),
				fixtureLogsSection, fixtureMain, "is not a plain literal region"},
			{"mapping DEPLOY_REGION value fails", units,
				mutate(t, fixtureCI, "DEPLOY_REGION: us-central1", "DEPLOY_REGION: {a: b}"),
				fixtureLogsSection, fixtureMain, "is not a plain literal region"},
			{"CLOUDSDK_RUN_REGION env key fails", units,
				mutate(t, fixtureCI, "      DEPLOY_REGION: us-central1\n", "      DEPLOY_REGION: us-central1\n      CLOUDSDK_RUN_REGION: europe-west1\n"),
				fixtureLogsSection, fixtureMain, "ci.yml:10: key CLOUDSDK_RUN_REGION names a region"},
			{"action region input fails", units,
				mutate(t, fixtureCI, "      - uses: actions/checkout@v7\n", "      - uses: some/deploy@v1\n        with:\n          region: europe-west1\n"),
				fixtureLogsSection, fixtureMain, "key region names a region"},
			{"region key under defaults.run fails", units,
				mutate(t, fixtureCI, "    shell: bash\n", "    shell: bash\n    Region: europe-west1\n"),
				fixtureLogsSection, fixtureMain, "key Region names a region"},
			{"mapping step run value fails", units,
				deployStep("        run:\n          script: gcloud run services replace f --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, "run value is not a scalar"},
			{"sequence step run value fails", units,
				deployStep("        run:\n          - gcloud run services replace f --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, "run value is not a scalar"},
			{"aliased step is read as a step", units,
				"x-step: &s\n  run: gcloud run services replace f --region europe-west1\n" +
					mutate(t, fixtureCI, fixtureDeployStep, "      - *s\n"),
				fixtureLogsSection, fixtureMain, badFlag},
			{"YAML deeper than the walk limit fails", units,
				fixtureCI + "deep: " + strings.Repeat("[", ciYAMLDepthLimit+2) + strings.Repeat("]", ciYAMLDepthLimit+2) + "\n",
				fixtureLogsSection, fixtureMain, "nests deeper than"},
			{"ci.yml that is not YAML fails", units, "jobs: [unclosed\n",
				fixtureLogsSection, fixtureMain, "does not parse as YAML"},
			{"no gcloud command in ci fails", units,
				"jobs:\n  deploy:\n    env:\n      DEPLOY_REGION: us-central1\n    steps:\n      - run: echo deploy\n",
				fixtureLogsSection, fixtureMain, "runs no gcloud command"},
			{"gcloud outside a step run key is not a command", units,
				"jobs:\n  deploy:\n    env:\n      DEPLOY_REGION: us-central1\n      CMD: gcloud run services replace f --region \"$DEPLOY_REGION\"\n    steps:\n      - run: echo deploy\n",
				fixtureLogsSection, fixtureMain, "runs no gcloud command"},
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
