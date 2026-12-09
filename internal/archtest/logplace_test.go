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
	"unicode"
	"unicode/utf8"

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
	// regionOwnerRE is the one accepted form of the CLOUDSDK_RUN_REGION value.
	regionOwnerRE = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	// gcloudWordRE finds a gcloud command in a run script.
	gcloudWordRE = regexp.MustCompile(`\bgcloud\b`)
	// unitLabelRE finds every mention of a Cloud Run unit label.
	unitLabelRE = regexp.MustCompile(`service_name|job_name`)
)

// logFact is one fact the README Logs section must state, and what a single
// sentence of it has to hold for the fact to count as stated: whole code
// spans and words in its prose (outside code spans and blocks,
// case-insensitive). Requiring them in one sentence ties each word to the
// value it is about, so a word left behind after its fact is deleted does not
// pass.
type logFact struct {
	what  string
	spans []string
	words []string
}

// logFacts are the facts the README Logs section states whatever the deploy
// units are; the destination fact names each unit's project (destinationFact).
// Retention and read access are set in Google Cloud, not in this repo, so the
// section points there and states no value of its own (forbiddenLogTokens).
var logFacts = []logFact{
	{what: "that the units write to stdout", words: []string{"stdout", "JSON"}},
	{what: "that retention and read access are set in Google Cloud and where to look them up",
		words: []string{"retention", "read access", "Google Cloud", "Logs Storage", "IAM"}},
}

// forbiddenLogRE finds, case-insensitively, a candidate value of a retention
// period (a time-unit word), a log bucket name (_Default or _Required) or an
// IAM role (roles/ and the rest of the role): values the repo does not set,
// which the README Logs section must not state. A candidate counts only at
// word boundaries (forbiddenTokens).
var forbiddenLogRE = regexp.MustCompile(`(?i)roles/[\p{L}\p{N}_.\-/]*|_default|_required|(?:day|week|month|year|hour|minute|second)s?`)

// htmlCommentRE matches an HTML comment, across lines; an unclosed one runs
// to the end, as it does in Markdown. It is applied only inside real
// Markdown HTML nodes (commentRanges), never to code.
var htmlCommentRE = regexp.MustCompile(`(?s)<!--.*?(-->|$)`)

// isWordRune reports whether r is a letter or a digit; every other rune
// (spaces, any dash, '=', ':', '/', quotes, backticks, punctuation) is a
// boundary.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// forbiddenTokens returns each forbidden value in text (hidden comments
// already blanked) with its 1-based line: each match of forbiddenLogRE with
// no letter right before it and no letter or digit right after it
// (isWordRune); any other rune, or the line's edge, is a boundary. A digit may
// come before, so "30days" counts. So "30 days—check", "30-day",
// "bucket=_Default" and "role=roles/logging.viewer" are each found, and
// "Sunday" or "weekday" is not.
func forbiddenTokens(text string) (lines []int, tokens []string) {
	for i, line := range strings.Split(text, "\n") {
		for _, loc := range forbiddenLogRE.FindAllStringIndex(line, -1) {
			before, _ := utf8.DecodeLastRuneInString(line[:loc[0]])
			after, _ := utf8.DecodeRuneInString(line[loc[1]:])
			if (loc[0] > 0 && unicode.IsLetter(before)) || (loc[1] < len(line) && isWordRune(after)) {
				continue
			}
			lines = append(lines, i+1)
			tokens = append(tokens, line[loc[0]:loc[1]])
		}
	}
	return lines, tokens
}

// destinationFact is the fact that the logs land in Cloud Logging in project.
func destinationFact(project string) logFact {
	return logFact{what: "where the logs land", spans: []string{project}, words: []string{"Cloud Logging"}}
}

// needs says what one sentence must hold for f, for a diagnostic.
func (f logFact) needs() string {
	var parts []string
	for _, w := range f.words {
		parts = append(parts, fmt.Sprintf("the word %q", w))
	}
	for _, s := range f.spans {
		parts = append(parts, fmt.Sprintf("the code span `%s`", s))
	}
	return strings.Join(parts, ", ")
}

// sentence is one sentence of a paragraph of the Logs section.
type sentence struct {
	prose string          // its text outside code spans
	spans map[string]bool // its whole code spans
}

// holds reports whether s states f.
func (s sentence) holds(f logFact) bool {
	for _, sp := range f.spans {
		if !s.spans[sp] {
			return false
		}
	}
	for _, w := range f.words {
		if !strings.Contains(strings.ToLower(s.prose), strings.ToLower(w)) {
			return false
		}
	}
	return true
}

// sentenceEndRE ends a sentence inside a paragraph's text.
var sentenceEndRE = regexp.MustCompile(`[.!?]+\s+`)

// paragraphToken is a run of text or one code span of a paragraph.
type paragraphToken struct {
	value string
	span  bool
}

// splitSentences splits a paragraph's tokens into sentences. A code span
// never ends a sentence; text ends one at terminal punctuation followed by
// space, and the paragraph's end ends the last.
func splitSentences(tokens []paragraphToken) []sentence {
	var out []sentence
	cur := sentence{spans: map[string]bool{}}
	flush := func() {
		if strings.TrimSpace(cur.prose) != "" || len(cur.spans) > 0 {
			out = append(out, cur)
		}
		cur = sentence{spans: map[string]bool{}}
	}
	for _, tok := range tokens {
		if tok.span {
			cur.spans[tok.value] = true
			continue
		}
		start := 0
		for _, loc := range sentenceEndRE.FindAllStringIndex(tok.value, -1) {
			cur.prose += tok.value[start:loc[1]]
			start = loc[1]
			flush()
		}
		cur.prose += tok.value[start:]
	}
	flush()
	return out
}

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

// ciOwnerKey is the one declaration of the Cloud Run region: gcloud reads the
// run/region property from it, so the deploy job's gcloud run commands carry
// no --region flag. ciOwnerPath is the one place it may be declared, the
// deploy job's env, which every step of that job (migrate and service) reads.
// ciDeployStepsPath is the steps list of that job; only its steps see it.
const (
	ciOwnerKey        = "CLOUDSDK_RUN_REGION"
	ciOwnerPath       = "jobs.deploy.env"
	ciDeployStepsPath = "jobs.deploy.steps"
)

// ciRegionSetters are the texts that set or re-point the Cloud Run region: the
// flag, the gcloud property and the prefix of every gcloud property variable.
// No decoded scalar or mapping key of ci.yml may contain one, except the one
// ciOwnerKey key at ciOwnerPath. The check is a substring check over the
// decoded YAML, so it needs no knowledge of shell comments, continuations or
// quoting: a setter anywhere in a script fails, even one bash would ignore.
var ciRegionSetters = []string{"--region", "run/region", "CLOUDSDK_"}

// gcloudRunSpec is what one allowed gcloud run command may carry: the exact
// flags it uses today, none of which sets a region or loads settings from
// elsewhere, and how many positional arguments it takes.
type gcloudRunSpec struct {
	flags []string
	args  int
}

// gcloudRunAllowed is the allow-list of the gcloud commands the deploy job may
// run, keyed by the two words after "gcloud run". Any other gcloud command,
// and any flag not listed for its command (--flags-file, --configuration,
// --region in any spelling, a global flag, a short flag), fails: a flag the
// guard has not reviewed can set the region or load it from a file.
var gcloudRunAllowed = map[string]gcloudRunSpec{
	"jobs replace":     {args: 1},
	"jobs execute":     {flags: []string{"--wait"}, args: 1},
	"services replace": {args: 1},
}

// gcloudArgRE is the one accepted form of a positional argument: a plain
// lower-case word, or a double-quoted path under $RUNNER_TEMP (an absolute
// path, so it cannot expand to a flag). Any other word, such as an unquoted
// or other variable, a shell operator or a comment, fails.
var gcloudArgRE = regexp.MustCompile(`^([a-z][a-z0-9-]*|"\$RUNNER_TEMP/[A-Za-z0-9._-]+")$`)

// gcloudLogicalLines splits a run script into the lines bash runs, joining a
// line that ends in a backslash with the next.
func gcloudLogicalLines(script string) []string {
	var lines []string
	cur := ""
	for _, l := range strings.Split(script, "\n") {
		if strings.HasSuffix(l, `\`) {
			cur += strings.TrimSuffix(l, `\`) + " "
			continue
		}
		lines = append(lines, cur+l)
		cur = ""
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

// checkGcloudRun checks one logical script line that mentions gcloud against
// gcloudRunAllowed: it must be exactly an allowed gcloud run command, with
// only its listed flags and its count of plain positional arguments.
func checkGcloudRun(line string) error {
	f := strings.Fields(line)
	if len(f) < 4 || f[0] != "gcloud" || f[1] != "run" {
		return fmt.Errorf("line %q is not one of the allowed gcloud run commands (jobs replace, jobs execute, services replace)", strings.TrimSpace(line))
	}
	cmd := f[2] + " " + f[3]
	spec, ok := gcloudRunAllowed[cmd]
	if !ok {
		return fmt.Errorf("gcloud run %s is not one of the allowed gcloud run commands (jobs replace, jobs execute, services replace)", cmd)
	}
	args := 0
	for _, w := range f[4:] {
		if strings.HasPrefix(w, "-") {
			allowed := false
			for _, a := range spec.flags {
				allowed = allowed || w == a
			}
			if !allowed {
				return fmt.Errorf("gcloud run %s carries flag %q, which is not in its allow-list %q", cmd, w, spec.flags)
			}
			continue
		}
		if !gcloudArgRE.MatchString(w) {
			return fmt.Errorf("gcloud run %s carries argument %q, which is not a plain word or a quoted $RUNNER_TEMP path", cmd, w)
		}
		args++
	}
	if args != spec.args {
		return fmt.Errorf("gcloud run %s takes %d positional argument(s), found %d", cmd, spec.args, args)
	}
	return nil
}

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

// ciOwner is one CLOUDSDK_RUN_REGION declaration: its value, the ci.yml line
// of its key and the key path of the mapping that holds it.
type ciOwner struct {
	value *yaml.Node
	line  int
	path  string
}

// ciWalk collects, from the decoded ci.yml, the CLOUDSDK_RUN_REGION
// declarations and the step-level run scripts, failing on anything it cannot
// read and on any other text that sets the region.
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

// regionSetter returns the first of ciRegionSetters that s contains, or "".
func regionSetter(s string) string {
	for _, f := range ciRegionSetters {
		if strings.Contains(s, f) {
			return f
		}
	}
	return ""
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
	case yaml.ScalarNode:
		if f := regionSetter(n.Value); f != "" {
			return fmt.Errorf("%s:%d: value at %s contains %q; only the one %s key at %s may set the Cloud Run region", ciPath, n.Line, path, f, ciOwnerKey, ciOwnerPath)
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
			switch f := regionSetter(k.Value); {
			case k.Value == ciOwnerKey:
				w.owners = append(w.owners, ciOwner{value: v, line: k.Line, path: path})
			case f != "":
				return fmt.Errorf("%s:%d: key %s at %s contains %q; only the one %s key at %s may set the Cloud Run region", ciPath, k.Line, k.Value, path, f, ciOwnerKey, ciOwnerPath)
			case strings.Contains(strings.ToLower(k.Value), "region"):
				return fmt.Errorf("%s:%d: key %s names a region other than the one %s declaration, so the guard cannot prove where Cloud Run deploys", ciPath, k.Line, k.Value, ciOwnerKey)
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

// ciDeployRegion decodes ci.yml with a YAML parser and returns the Cloud Run
// region its deploy job declares as CLOUDSDK_RUN_REGION. It fails when the
// file does not parse; when any decoded scalar or mapping key other than the
// owner key contains --region, run/region or CLOUDSDK_, or any other key names
// a region; when CLOUDSDK_RUN_REGION is declared other than exactly once, or
// anywhere but jobs.deploy.env, or is not a plain literal region; when a
// step-level run value is not a scalar; when a step that runs gcloud lies
// outside the deploy job, which alone sees the owner; when a script line that
// mentions gcloud is not an allowed gcloud run command carrying only its
// allow-listed flags (gcloudRunAllowed); and when no run step
// runs gcloud. Comments are not part of the decoded YAML, and folded or
// literal scripts are read as the strings the shell runs.
func ciDeployRegion(ci string) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(ci), &doc); err != nil {
		return "", fmt.Errorf("%s does not parse as YAML: %v", ciPath, err)
	}
	var w ciWalk
	if err := w.walk(&doc, 0, ciOther, ""); err != nil {
		return "", err
	}
	for _, o := range w.owners {
		if o.path != ciOwnerPath {
			return "", fmt.Errorf("%s:%d: %s is declared at %s.%s; it must be declared only at %s.%s, which every deploy step reads", ciPath, o.line, ciOwnerKey, o.path, ciOwnerKey, ciOwnerPath, ciOwnerKey)
		}
	}
	if len(w.owners) != 1 {
		return "", fmt.Errorf("%s declares %s %d times; it must be declared exactly once, at %s.%s", ciPath, ciOwnerKey, len(w.owners), ciOwnerPath, ciOwnerKey)
	}
	owner := w.owners[0]
	v := owner.value
	if v.Kind != yaml.ScalarNode || v.Style != 0 || !regionOwnerRE.MatchString(v.Value) {
		return "", fmt.Errorf("%s:%d: %s value %q is not a plain literal region", ciPath, owner.line, ciOwnerKey, v.Value)
	}
	gcloudSteps := 0
	for _, r := range w.runs {
		if !gcloudWordRE.MatchString(r.script) {
			continue
		}
		if !strings.HasPrefix(r.path, ciDeployStepsPath+"[") {
			return "", fmt.Errorf("%s:%d: step %q at %s runs gcloud outside the deploy job, where %s is not set", ciPath, r.line, r.name, r.path, ciOwnerKey)
		}
		for _, l := range gcloudLogicalLines(r.script) {
			if !gcloudWordRE.MatchString(l) {
				continue
			}
			if err := checkGcloudRun(l); err != nil {
				return "", fmt.Errorf("%s:%d: step %q at %s: %v", ciPath, r.line, r.name, r.path, err)
			}
		}
		gcloudSteps++
	}
	if gcloudSteps == 0 {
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

const fixtureGoogleCloudSentence = "Retention and read access are set in Google Cloud, not in this repo: look up retention on the Logs Storage page of Cloud Logging, and who can read the logs on the project's IAM page."

const fixtureLogsSection = "## Deploying (Cloud Run)\n\nHow it deploys.\n\n### Logs\n\n" +
	"Both units write JSON to stdout, which lands in Cloud Logging in project `softsrv-206519` (region `us-central1`).\n\n" +
	fixtureGoogleCloudSentence + "\n\n" +
	"Read them in the Logs Explorer of that project, or run `gcloud logging read '<filter>' --project <project>`.\n\n" +
	fixtureServiceBlock + fixtureJobBlock +
	"## Review\n\nReview text.\n"

// fixtureDeployStep is the service deploy step of fixtureCI; region fixtures
// replace it.
const fixtureDeployStep = "      - name: Deploy to Cloud Run\n" +
	"        run: gcloud run services replace f\n"

// fixtureCI has the live shape of ci.yml: a workflow-level defaults.run
// settings mapping, the deploy job's one CLOUDSDK_RUN_REGION and run steps
// whose gcloud run commands carry no --region flag.
const fixtureCI = "defaults:\n  run:\n    shell: bash\n\njobs:\n  deploy:\n" +
	"    env:\n      IMAGE: us-central1-docker.pkg.dev/p/r/i:sha\n      CLOUDSDK_RUN_REGION: us-central1\n" +
	"    steps:\n      - uses: actions/checkout@v7\n" +
	"      - name: Migrate the database\n        run: |\n" +
	"          gcloud run jobs replace f\n" +
	"          gcloud run jobs execute chorus-migrate --wait\n" +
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

	t.Run("RealCIPassesAllowList", func(t *testing.T) {
		region, err := ciDeployRegion(readRepoFile(t, root, ciPath))
		if err != nil || region == "" {
			t.Errorf("real %s: region %q, err %v; want its gcloud run commands on the allow-list", ciPath, region, err)
		}
	})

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
			{"destination word removed fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "which lands in Cloud Logging", "which lands in a log store"),
				fixtureMain, "does not say where the logs land"},
			{"stdout word removed fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "to stdout, which", "somewhere, which"),
				fixtureMain, "does not say that the units write to stdout"},

			// 1.10: retention and read access are pointed to in Google Cloud,
			// and no line of the section's source (prose, headings, code
			// spans, fenced or indented code) states a period, bucket or role.
			{"Google Cloud sentence removed fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, fixtureGoogleCloudSentence+"\n\n", ""),
				fixtureMain, "does not say that retention and read access are set in Google Cloud"},
			{"Logs Storage pointer dropped fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "on the Logs Storage page of Cloud Logging", "somewhere"),
				fixtureMain, "does not say that retention and read access are set in Google Cloud"},
			{"IAM pointer dropped fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "on the project's IAM page", "elsewhere"),
				fixtureMain, "does not say that retention and read access are set in Google Cloud"},
			{"retention period in prose fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Records are kept 30 days.\n\n## Review"),
				fixtureMain, `Logs section holds "days"`},
			{"hyphenated period in prose fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "It has a 30-day window.\n\n## Review"),
				fixtureMain, `Logs section holds "day"`},
			{"period in a sub-heading fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "#### Retention: 30 days\n\n## Review"),
				fixtureMain, `Logs section holds "days"`},
			{"bucket in a code span fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Records stay in the `_Default` bucket.\n\n## Review"),
				fixtureMain, `Logs section holds "_Default"`},
			{"_Required bucket fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Audit logs go to _Required.\n\n## Review"),
				fixtureMain, `Logs section holds "_Required"`},
			{"role in an indented code block fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Grant:\n\n    roles/logging.viewer\n\n## Review"),
				fixtureMain, `Logs section holds "roles/logging.viewer"`},
			{"week in a sentence fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Check them every Week.\n\n## Review"),
				fixtureMain, `Logs section holds "Week"`},
			{"second in a fenced block fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", fence+"\nwait one second\n"+fence+"\n\n## Review"),
				fixtureMain, `Logs section holds "second"`},
			{"fenced comment line does not end the section", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", fence+"\n# a shell comment\n"+fence+"\n\nRecords are kept 30 days.\n\n## Review"),
				fixtureMain, `Logs section holds "days"`},
			{"forbidden token on the last line of a section that ends the file fails", units, fixtureCI,
				strings.TrimSuffix(mutate(t, fixtureLogsSection, "## Review\n\nReview text.\n", ""), "\n") + "\n\nKept 30 days.",
				fixtureMain, `Logs section holds "days"`},
			{"forbidden token reports its README line", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Records are kept 30 days.\n\n## Review"),
				fixtureMain, "README.md:25: Logs section holds"},
			{"forbidden token inside an HTML comment passes", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "<!-- kept 30 days in _Default,\nroles/logging.viewer -->\n\n## Review"),
				fixtureMain, ""},
			{"forbidden token in an inline HTML comment passes", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "See Google Cloud. <!-- kept 30 days in _Default --> Done.\n\n## Review"),
				fixtureMain, ""},
			{"period before an em dash fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Records are kept 30 days—check Logs Storage for changes.\n\n## Review"),
				fixtureMain, `Logs section holds "days"`},
			{"bucket after an equals sign fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Set bucket=_Default there.\n\n## Review"),
				fixtureMain, `Logs section holds "_Default"`},
			{"role after an equals sign fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Grant role=roles/logging.viewer there.\n\n## Review"),
				fixtureMain, `Logs section holds "roles/logging.viewer"`},
			{"period glued to its number fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Kept (30days).\n\n## Review"),
				fixtureMain, `Logs section holds "days"`},
			{"period in quotes after a colon fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "retention:\"30 Months\"\n\n## Review"),
				fixtureMain, `Logs section holds "Months"`},
			{"comment shown in a fenced block fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", fence+"html\n<!-- Records are kept 30 days -->\n"+fence+"\n\n## Review"),
				fixtureMain, `Logs section holds "days"`},
			{"comment shown in an indented block fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Example:\n\n    <!-- bucket _Default -->\n\n## Review"),
				fixtureMain, `Logs section holds "_Default"`},
			{"comment shown in a code span fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Write `<!-- roles/logging.viewer -->` there.\n\n## Review"),
				fixtureMain, `Logs section holds "roles/logging.viewer"`},
			{"words holding a unit inside pass", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "On a weekday or Sunday, monthly yearly secondary hourly _Defaults.\n\n## Review"),
				fixtureMain, ""},
			{"forbidden token after the section passes", units, fixtureCI,
				fixtureLogsSection + "\nReviews take two days.\n",
				fixtureMain, ""},
			{"forbidden token after an empty heading that ends the section passes", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "###\n\nReviews take two days.\n\n## Review"),
				fixtureMain, ""},
			{"setext heading ends the section", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "Review\n------\n\nReviews take two days.\n\n## Other"),
				fixtureMain, ""},
			{"project repeated in the section fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "--project <project>", "--project softsrv-206519"),
				fixtureMain, "names project softsrv-206519 2 times"},
			{"stdout without the JSON format fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "write JSON to stdout", "write text to stdout"),
				fixtureMain, "does not say that the units write to stdout"},
			{"destination without the project in its sentence fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "which lands in Cloud Logging in project", "which lands in Cloud Logging. Our project is"),
				fixtureMain, "does not say where the logs land"},
			{"destination without the region in its sentence fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "(region `us-central1`).\n\n", ".\n\nWe deploy to `us-central1`.\n\n"),
				fixtureMain, "does not say where the logs land"},

			// Region (1.6, 1.8, 1.9): ci.yml is decoded as YAML; CLOUDSDK_RUN_REGION
			// at jobs.deploy.env is the one owner, and no other decoded scalar or
			// key may contain --region, run/region or CLOUDSDK_.
			{"region differs from the CLOUDSDK_RUN_REGION owner fails", units,
				mutate(t, fixtureCI, "CLOUDSDK_RUN_REGION: us-central1", "CLOUDSDK_RUN_REGION: europe-west1"),
				fixtureLogsSection, fixtureMain, "does not name region europe-west1"},
			{"region absent from README fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "us-central1", "elsewhere"),
				fixtureMain, "does not name region us-central1"},
			{"job-level defaults.run settings mapping passes", units,
				mutate(t, fixtureCI, "  deploy:\n", "  deploy:\n    defaults:\n      run:\n        shell: bash\n"),
				fixtureLogsSection, fixtureMain, ""},
			{"folded command across YAML lines passes", units,
				deployStep("        run: >-\n          gcloud\n          run services replace f\n"),
				fixtureLogsSection, fixtureMain, ""},
			{"YAML comments are not evidence", units,
				mutate(t, mutate(t, fixtureCI, "      CLOUDSDK_RUN_REGION: us-central1\n", "      # CLOUDSDK_RUN_REGION: europe-west1\n      CLOUDSDK_RUN_REGION: us-central1\n"),
					fixtureDeployStep, "      # - run: gcloud run services replace f --region europe-west1\n"+fixtureDeployStep),
				fixtureLogsSection, fixtureMain, ""},

			// 1.9: a region setter anywhere in a decoded value fails, whatever
			// bash would make of it.
			{"region flag on a deploy command fails", units,
				deployStep("        run: gcloud run services replace f --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, `value at jobs.deploy.steps[2].run contains "--region"`},
			{"region flag passing the owner fails", units,
				deployStep("        run: gcloud run services replace f --region \"$CLOUDSDK_RUN_REGION\"\n"),
				fixtureLogsSection, fixtureMain, `contains "--region"`},
			{"region flag in the = form fails", units,
				deployStep("        run: gcloud run services replace f --region=europe-west1\n"),
				fixtureLogsSection, fixtureMain, `contains "--region"`},
			{"region flag in a commented line of a run block fails", units,
				deployStep("        run: |\n          # gcloud run services replace f --region \"$DEPLOY_REGION\"\n          gcloud run services replace f\n"),
				fixtureLogsSection, fixtureMain, `contains "--region"`},
			{"region flag in a trailing shell comment fails", units,
				deployStep("        run: |\n          gcloud run services replace f # --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, `contains "--region"`},
			{"region flag on a continuation line fails", units,
				deployStep("        run: |\n          gcloud run services replace f \\\n            --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, `contains "--region"`},
			{"region flag in a folded command fails", units,
				deployStep("        run: >-\n          gcloud\n          run services replace f --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, `contains "--region"`},
			{"gcloud config set run/region fails", units,
				mutate(t, fixtureCI, "          gcloud run jobs replace f\n", "          gcloud config set run/region europe-west1\n          gcloud run jobs replace f\n"),
				fixtureLogsSection, fixtureMain, `value at jobs.deploy.steps[1].run contains "run/region"`},
			{"script exporting CLOUDSDK_RUN_REGION to GITHUB_ENV fails", units,
				mutate(t, fixtureCI, "          gcloud run jobs replace f\n", "          echo CLOUDSDK_RUN_REGION=europe-west1 >> \"$GITHUB_ENV\"\n          gcloud run jobs replace f\n"),
				fixtureLogsSection, fixtureMain, `contains "CLOUDSDK_"`},
			{"region flag in an action input value fails", units,
				mutate(t, fixtureCI, "      - uses: actions/checkout@v7\n", "      - uses: some/deploy@v1\n        with:\n          flags: --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, `value at jobs.deploy.steps[0].with.flags contains "--region"`},
			{"region flag in an env value fails", units,
				mutate(t, fixtureCI, "      IMAGE: us-central1-docker.pkg.dev/p/r/i:sha\n", "      IMAGE: us-central1-docker.pkg.dev/p/r/i:sha\n      FLAGS: --region europe-west1\n"),
				fixtureLogsSection, fixtureMain, `value at jobs.deploy.env.FLAGS contains "--region"`},
			{"another CLOUDSDK_ env key fails", units,
				mutate(t, fixtureCI, "      CLOUDSDK_RUN_REGION: us-central1\n", "      CLOUDSDK_RUN_REGION: us-central1\n      CLOUDSDK_CORE_PROJECT: other\n"),
				fixtureLogsSection, fixtureMain, `ci.yml:10: key CLOUDSDK_CORE_PROJECT at jobs.deploy.env contains "CLOUDSDK_"`},
			{"region flag as a mapping key fails", units,
				mutate(t, fixtureCI, "      - uses: actions/checkout@v7\n", "      - uses: some/deploy@v1\n        with:\n          --region: europe-west1\n"),
				fixtureLogsSection, fixtureMain, `key --region at jobs.deploy.steps[0].with contains "--region"`},
			{"aliased step with a region flag is read", units,
				"x-step: &s\n  run: gcloud run services replace f --region europe-west1\n" +
					mutate(t, fixtureCI, fixtureDeployStep, "      - *s\n"),
				fixtureLogsSection, fixtureMain, `contains "--region"`},

			// 1.9: every flag on a gcloud run command in the deploy job is on
			// that command's allow-list (gcloudRunAllowed); any other flag or
			// gcloud command fails, naming the command and the flag.
			{"flags file on the service command fails", units,
				deployStep("        run: gcloud run services replace f --flags-file=deploy/run-flags.yaml\n"),
				fixtureLogsSection, fixtureMain, `step "Deploy to Cloud Run" at jobs.deploy.steps[2]: gcloud run services replace carries flag "--flags-file=deploy/run-flags.yaml"`},
			{"flags file as a separate word fails", units,
				deployStep("        run: gcloud run services replace f --flags-file deploy/run-flags.yaml\n"),
				fixtureLogsSection, fixtureMain, `gcloud run services replace carries flag "--flags-file"`},
			{"flags file on a continuation line fails", units,
				deployStep("        run: |\n          gcloud run services replace f \\\n            --flags-file=deploy/run-flags.yaml\n"),
				fixtureLogsSection, fixtureMain, `carries flag "--flags-file=deploy/run-flags.yaml"`},
			{"flags file on the migrate job command fails", units,
				mutate(t, fixtureCI, "          gcloud run jobs replace f\n", "          gcloud run jobs replace f --flags-file=deploy/run-flags.yaml\n"),
				fixtureLogsSection, fixtureMain, `gcloud run jobs replace carries flag "--flags-file=deploy/run-flags.yaml"`},
			{"named configuration on the service command fails", units,
				deployStep("        run: gcloud run services replace f --configuration=other\n"),
				fixtureLogsSection, fixtureMain, `gcloud run services replace carries flag "--configuration=other"`},
			{"unknown flag on the service command fails", units,
				deployStep("        run: gcloud run services replace f --no-such-flag\n"),
				fixtureLogsSection, fixtureMain, `gcloud run services replace carries flag "--no-such-flag"`},
			{"global project flag fails", units,
				mutate(t, fixtureCI, "chorus-migrate --wait\n", "chorus-migrate --wait --project=other\n"),
				fixtureLogsSection, fixtureMain, `gcloud run jobs execute carries flag "--project=other"`},
			{"short flag fails", units,
				deployStep("        run: gcloud run services replace f -q\n"),
				fixtureLogsSection, fixtureMain, `carries flag "-q"`},
			{"flag allowed only on another command fails", units,
				deployStep("        run: gcloud run services replace f --wait\n"),
				fixtureLogsSection, fixtureMain, `gcloud run services replace carries flag "--wait"`},
			{"allowed flag with a value fails", units,
				mutate(t, fixtureCI, "chorus-migrate --wait\n", "chorus-migrate --wait=false\n"),
				fixtureLogsSection, fixtureMain, `gcloud run jobs execute carries flag "--wait=false"`},
			{"flags from a variable fail", units,
				deployStep("        run: gcloud run services replace f $FLAGS\n"),
				fixtureLogsSection, fixtureMain, `gcloud run services replace carries argument "$FLAGS"`},
			{"chained command fails", units,
				deployStep("        run: gcloud run services replace f && echo done\n"),
				fixtureLogsSection, fixtureMain, `gcloud run services replace carries argument "&&"`},
			{"extra positional argument fails", units,
				deployStep("        run: gcloud run services replace f g\n"),
				fixtureLogsSection, fixtureMain, "gcloud run services replace takes 1 positional argument(s), found 2"},
			{"gcloud run command not on the allow-list fails", units,
				deployStep("        run: gcloud run deploy chorus --source .\n"),
				fixtureLogsSection, fixtureMain, "gcloud run deploy chorus is not one of the allowed gcloud run commands"},
			{"gcloud configuration switch fails", units,
				mutate(t, fixtureCI, "          gcloud run jobs replace f\n", "          gcloud config configurations activate other\n          gcloud run jobs replace f\n"),
				fixtureLogsSection, fixtureMain, `line "gcloud config configurations activate other" is not one of the allowed gcloud run commands`},
			{"gcloud in a shell comment fails", units,
				deployStep("        run: |\n          # gcloud run services replace f --flags-file=x\n          gcloud run services replace f\n"),
				fixtureLogsSection, fixtureMain, `line "# gcloud run services replace f --flags-file=x" is not one of the allowed`},
			{"live-shaped quoted RUNNER_TEMP paths pass", units,
				mutate(t, mutate(t, fixtureCI, "gcloud run jobs replace f\n", "gcloud run jobs replace \"$RUNNER_TEMP/migrate-job.yaml\"\n"),
					"gcloud run services replace f\n", "gcloud run services replace \"$RUNNER_TEMP/service.yaml\"\n"),
				fixtureLogsSection, fixtureMain, ""},
			{"unquoted RUNNER_TEMP path fails", units,
				deployStep("        run: gcloud run services replace $RUNNER_TEMP/service.yaml\n"),
				fixtureLogsSection, fixtureMain, `carries argument "$RUNNER_TEMP/service.yaml"`},

			// 1.8 and 1.9: the owner is declared once, only at jobs.deploy.env.
			{"second CLOUDSDK_RUN_REGION at step level fails", units,
				deployStep("        env:\n          CLOUDSDK_RUN_REGION: europe-west1\n        run: gcloud run services replace f\n"),
				fixtureLogsSection, fixtureMain, "CLOUDSDK_RUN_REGION is declared at jobs.deploy.steps[2].env.CLOUDSDK_RUN_REGION; it must be declared only at jobs.deploy.env.CLOUDSDK_RUN_REGION"},
			{"owner moved into the service step env fails", units,
				mutate(t, deployStep("        env:\n          CLOUDSDK_RUN_REGION: us-central1\n        run: gcloud run services replace f\n"),
					"      CLOUDSDK_RUN_REGION: us-central1\n    steps:", "    steps:"),
				fixtureLogsSection, fixtureMain, "CLOUDSDK_RUN_REGION is declared at jobs.deploy.steps[2].env.CLOUDSDK_RUN_REGION"},
			{"owner moved to the workflow env fails", units,
				"env:\n  CLOUDSDK_RUN_REGION: us-central1\n" + mutate(t, fixtureCI, "      CLOUDSDK_RUN_REGION: us-central1\n", ""),
				fixtureLogsSection, fixtureMain, "CLOUDSDK_RUN_REGION is declared at env.CLOUDSDK_RUN_REGION"},
			{"owner moved to another job's env fails", units,
				mutate(t, mutate(t, fixtureCI, "      CLOUDSDK_RUN_REGION: us-central1\n", ""), "jobs:\n", "jobs:\n  other:\n    env:\n      CLOUDSDK_RUN_REGION: us-central1\n"),
				fixtureLogsSection, fixtureMain, "CLOUDSDK_RUN_REGION is declared at jobs.other.env.CLOUDSDK_RUN_REGION"},
			{"owner declared twice in the deploy env fails", units,
				mutate(t, fixtureCI, "      CLOUDSDK_RUN_REGION: us-central1\n", "      CLOUDSDK_RUN_REGION: us-central1\n      CLOUDSDK_RUN_REGION: europe-west1\n"),
				fixtureLogsSection, fixtureMain, "declares CLOUDSDK_RUN_REGION 2 times"},
			{"missing CLOUDSDK_RUN_REGION fails", units,
				mutate(t, fixtureCI, "      CLOUDSDK_RUN_REGION: us-central1\n", ""),
				fixtureLogsSection, fixtureMain, "declares CLOUDSDK_RUN_REGION 0 times"},
			{"expression CLOUDSDK_RUN_REGION value fails", units,
				mutate(t, fixtureCI, "CLOUDSDK_RUN_REGION: us-central1", "CLOUDSDK_RUN_REGION: ${{ vars.REGION }}"),
				fixtureLogsSection, fixtureMain, "is not a plain literal region"},
			{"quoted CLOUDSDK_RUN_REGION value fails", units,
				mutate(t, fixtureCI, "CLOUDSDK_RUN_REGION: us-central1", `CLOUDSDK_RUN_REGION: "us-central1"`),
				fixtureLogsSection, fixtureMain, "is not a plain literal region"},
			{"mapping CLOUDSDK_RUN_REGION value fails", units,
				mutate(t, fixtureCI, "CLOUDSDK_RUN_REGION: us-central1", "CLOUDSDK_RUN_REGION: {a: b}"),
				fixtureLogsSection, fixtureMain, "is not a plain literal region"},

			// 1.8: every step that runs gcloud lies in jobs.deploy.steps.
			{"gcloud in a job that does not see the owner fails", units,
				mutate(t, fixtureCI, "jobs:\n", "jobs:\n  other:\n    steps:\n      - name: Stray\n        run: gcloud run services replace f\n"),
				fixtureLogsSection, fixtureMain, `step "Stray" at jobs.other.steps[0] runs gcloud outside the deploy job`},
			{"no gcloud command in ci fails", units,
				"jobs:\n  deploy:\n    env:\n      CLOUDSDK_RUN_REGION: us-central1\n    steps:\n      - run: echo deploy\n",
				fixtureLogsSection, fixtureMain, "runs no gcloud command"},
			{"gcloud outside a step run key is not a command", units,
				"jobs:\n  deploy:\n    env:\n      CLOUDSDK_RUN_REGION: us-central1\n      CMD: gcloud run services replace f\n    steps:\n      - run: echo deploy\n",
				fixtureLogsSection, fixtureMain, "runs no gcloud command"},

			// Other region keys and unreadable input still fail.
			{"action region input fails", units,
				mutate(t, fixtureCI, "      - uses: actions/checkout@v7\n", "      - uses: some/deploy@v1\n        with:\n          region: europe-west1\n"),
				fixtureLogsSection, fixtureMain, "key region names a region"},
			{"region key under defaults.run fails", units,
				mutate(t, fixtureCI, "    shell: bash\n", "    shell: bash\n    Region: europe-west1\n"),
				fixtureLogsSection, fixtureMain, "key Region names a region"},
			{"mapping step run value fails", units,
				deployStep("        run:\n          script: gcloud run services replace f\n"),
				fixtureLogsSection, fixtureMain, "run value is not a scalar"},
			{"sequence step run value fails", units,
				deployStep("        run:\n          - gcloud run services replace f\n"),
				fixtureLogsSection, fixtureMain, "run value is not a scalar"},
			{"YAML deeper than the walk limit fails", units,
				fixtureCI + "deep: " + strings.Repeat("[", ciYAMLDepthLimit+2) + strings.Repeat("]", ciYAMLDepthLimit+2) + "\n",
				fixtureLogsSection, fixtureMain, "nests deeper than"},
			{"ci.yml that is not YAML fails", units, "jobs: [unclosed\n",
				fixtureLogsSection, fixtureMain, "does not parse as YAML"},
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
