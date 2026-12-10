package archtest

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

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

// ciOwner is one declaration of the requested workflow key: its value, the
// ci.yml line of its key and the key path of the mapping that holds it.
type ciOwner struct {
	value *yaml.Node
	line  int
	path  string
}

// ciWalk collects, from the decoded ci.yml, the CLOUDSDK_RUN_REGION
// declarations and the step-level run scripts, failing on anything it cannot
// read and on any other text that sets the region.
type ciWalk struct {
	owners       []ciOwner
	runs         []ciRunStep
	deployEnvKey string // Optional additional declaration to collect from jobs.deploy.env.
	deployEnv    []ciOwner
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
			if path == ciOwnerPath && w.deployEnvKey != "" && k.Value == w.deployEnvKey {
				w.deployEnv = append(w.deployEnv, ciOwner{value: v, line: k.Line, path: path})
			}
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

// readCIWorkflow traverses the decoded workflow once per caller. An optional
// deploy env key uses the same path, alias and duplicate handling as the
// region declaration; callers decide which values to accept.
func readCIWorkflow(ci, deployEnvKey string) (ciWalk, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(ci), &doc); err != nil {
		return ciWalk{}, fmt.Errorf("%s does not parse as YAML: %v", ciPath, err)
	}
	w := ciWalk{deployEnvKey: deployEnvKey}
	if err := w.walk(&doc, 0, ciOther, ""); err != nil {
		return ciWalk{}, err
	}
	return w, nil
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
	w, err := readCIWorkflow(ci, "")
	if err != nil {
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
