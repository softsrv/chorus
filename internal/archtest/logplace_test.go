package archtest

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	// topKeyRE matches a top-level YAML key (no indentation).
	topKeyRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]*):`)
	// kindRE matches the top-level kind: line.
	kindRE = regexp.MustCompile(`^kind:\s*(\S+)\s*$`)
	// metaNameRE matches the name: line of a top-level metadata block (two spaces in).
	metaNameRE = regexp.MustCompile(`^  name:\s*(\S+)\s*$`)
	// saProjectRE extracts the project from a runtime service account email.
	saProjectRE = regexp.MustCompile(`serviceAccountName:\s*\S+@([a-z0-9-]+)\.iam\.gserviceaccount\.com`)
	// regionRE matches a gcloud --region flag and its value.
	regionRE = regexp.MustCompile(`--region\s+(\S+)`)
	// labelRefRE matches a Cloud Logging filter's service_name or job_name label value.
	labelRefRE = regexp.MustCompile(`resource\.labels\.(service_name|job_name)="([^"]*)"`)
)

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

// parseDeployUnit reads one deploy yaml with a line scan. It reports ok=false
// with no error for a kind other than Service or Job. It fails when the file
// has no kind, or when a Service or Job's name or project cannot be read: a
// unit must never drop out of the scan without a failure.
func parseDeployUnit(file, content string) (deployUnit, bool, error) {
	var kind, name string
	var projects []string
	top := ""
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := topKeyRE.FindStringSubmatch(line); m != nil {
			top = m[1]
			if k := kindRE.FindStringSubmatch(line); k != nil {
				kind = k[1]
			}
			continue
		}
		// Only the top-level metadata block's name counts; a nested metadata
		// block (spec.template.metadata) is indented further and is ignored.
		if top == "metadata" && name == "" {
			if m := metaNameRE.FindStringSubmatch(line); m != nil {
				name = strings.Trim(m[1], `"'`)
			}
		}
		if m := saProjectRE.FindStringSubmatch(line); m != nil {
			projects = append(projects, m[1])
		}
	}
	if kind == "" {
		return deployUnit{}, false, fmt.Errorf("%s: no top-level kind: line, so the unit cannot be classified", file)
	}
	if kind != "Service" && kind != "Job" {
		return deployUnit{}, false, nil
	}
	if name == "" {
		return deployUnit{}, false, fmt.Errorf("%s: %s has no top-level metadata.name", file, kind)
	}
	projects = uniqueStrings(projects)
	if len(projects) != 1 {
		return deployUnit{}, false, fmt.Errorf("%s: %s %s needs exactly one project in serviceAccountName, found %d", file, kind, name, len(projects))
	}
	return deployUnit{file: file, kind: kind, name: name, project: projects[0]}, true, nil
}

// collectDeployUnits parses every deploy yaml (keyed by its repo path) in path
// order. It returns the Service and Job units and one problem for each file
// that cannot be read as a unit.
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

// ciRegion returns the one region every --region flag in ci.yml names. It
// fails when there is none or when they disagree.
func ciRegion(ci string) (string, error) {
	var regions []string
	for _, m := range regionRE.FindAllStringSubmatch(ci, -1) {
		regions = append(regions, m[1])
	}
	regions = uniqueStrings(regions)
	switch len(regions) {
	case 0:
		return "", fmt.Errorf("ci.yml passes no --region to gcloud, so the region cannot be checked")
	case 1:
		return regions[0], nil
	default:
		return "", fmt.Errorf("ci.yml passes %d different --region values %v; the guard needs one", len(regions), regions)
	}
}

// logsSection returns the body of the first "### Logs" heading in the README,
// up to the next heading.
func logsSection(readme string) (string, bool) {
	lines := strings.Split(readme, "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == "### Logs" {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "#") {
			end = i
			break
		}
	}
	return strings.Join(lines[start+1:end], "\n"), true
}

// hasCodeCall reports whether src has a line whose code (before any //
// comment) contains call verbatim.
func hasCodeCall(src, call string) bool {
	for _, line := range strings.Split(src, "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		if strings.Contains(line, call) {
			return true
		}
	}
	return false
}

// containsToken reports whether text holds tok as a whole token, so that
// us-central1 does not match us-central10.
func containsToken(text, tok string) bool {
	re := regexp.MustCompile(`(^|[^A-Za-z0-9-])` + regexp.QuoteMeta(tok) + `($|[^A-Za-z0-9-])`)
	return re.MatchString(text)
}

// checkLogPlace returns one problem per way the README Logs section, the
// deploy units, ci.yml's region and the logger call sites disagree. An empty
// result means the declaration holds.
func checkLogPlace(units []deployUnit, ciYAML, readme, mainGo string) []string {
	var problems []string
	if len(units) == 0 {
		return []string{"no Cloud Run Service or Job deploy unit found: the guard is vacuous"}
	}
	section, ok := logsSection(readme)
	if !ok {
		return append(problems, "README.md has no \"### Logs\" section under Deploying (Cloud Run)")
	}
	declared := map[string]bool{}
	for _, u := range units {
		declared[u.label()+"="+u.name] = true
		if !strings.Contains(section, u.filter()) {
			problems = append(problems, fmt.Sprintf("README Logs section lacks the filter for %s %s: %s", u.kind, u.name, u.filter()))
		}
		if !containsToken(section, u.project) {
			problems = append(problems, fmt.Sprintf("README Logs section does not name project %s of %s %s", u.project, u.kind, u.name))
		}
	}
	for _, m := range labelRefRE.FindAllStringSubmatch(section, -1) {
		if !declared[m[1]+"="+m[2]] {
			problems = append(problems, fmt.Sprintf("README Logs section names %s=%q, which no tracked deploy unit declares (stale)", m[1], m[2]))
		}
	}
	region, err := ciRegion(ciYAML)
	if err != nil {
		problems = append(problems, err.Error())
	} else if !containsToken(section, region) {
		problems = append(problems, fmt.Sprintf("README Logs section does not name region %s that ci.yml deploys to", region))
	}
	problems = append(problems, checkStdout(mainGo)...)
	return problems
}

// checkStdout requires the server and the migrate mode in main.go to pass
// os.Stdout to their loggers, so their JSON reaches Cloud Logging.
func checkStdout(mainGo string) []string {
	var problems []string
	for _, call := range []string{
		`runMigrate(context.Background(), os.LookupEnv, os.Stdout)`,
		`setupLogger(cfg.AppEnv, os.Stdout)`,
	} {
		if !hasCodeCall(mainGo, call) {
			problems = append(problems, fmt.Sprintf("cmd/app/main.go does not call %s: the logs would not reach stdout", call))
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

const fixtureLogsSection = "## Deploying (Cloud Run)\n\n### Logs\n\n" +
	"Read them in Logs Explorer (project `softsrv-206519`, region `us-central1`) with one of these filters:\n\n" +
	"- Service `chorus`: `resource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"chorus\"`\n" +
	"- Job `chorus-migrate`: `resource.type=\"cloud_run_job\" AND resource.labels.job_name=\"chorus-migrate\"`\n\n" +
	"## Review\n\nReview text.\n"

const fixtureCI = "gcloud run jobs replace f --region us-central1\ngcloud run services replace f --region us-central1\n"

const fixtureMain = "\tos.Exit(runMigrate(context.Background(), os.LookupEnv, os.Stdout)) //nolint:forbidigo\n" +
	"\tsetupLogger(cfg.AppEnv, os.Stdout)\n"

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
				mutate(t, fixtureLogsSection, "- Job `chorus-migrate`: `resource.type=\"cloud_run_job\" AND resource.labels.job_name=\"chorus-migrate\"`\n", ""),
				fixtureMain, "lacks the filter for Job chorus-migrate"},
			{"missing project fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "softsrv-206519", "softsrv-000000"),
				fixtureMain, "does not name project softsrv-206519"},
			{"stale service name fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "- Old: `resource.labels.service_name=\"chorus-old\"`\n\n## Review"),
				fixtureMain, "service_name=\"chorus-old\", which no tracked deploy unit declares"},
			{"stale job label on a service fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "## Review", "- Wrong: `resource.labels.job_name=\"chorus\"`\n\n## Review"),
				fixtureMain, "job_name=\"chorus\", which no tracked deploy unit declares"},
			{"zero units fails", nil, fixtureCI, fixtureLogsSection, fixtureMain, "no Cloud Run Service or Job deploy unit found"},
			{"missing logs section fails", units, fixtureCI, "## Deploying (Cloud Run)\n\nNo logs here.\n", fixtureMain, "no \"### Logs\" section"},
			{"region differs from ci fails", units,
				mutate(t, fixtureCI, "--region us-central1", "--region europe-west1"),
				fixtureLogsSection, fixtureMain, "does not name region europe-west1"},
			{"region absent from README fails", units, fixtureCI,
				mutate(t, fixtureLogsSection, "us-central1", "elsewhere"),
				fixtureMain, "does not name region us-central1"},
			{"two regions in ci fail", units,
				fixtureCI + "gcloud run jobs execute j --region europe-west1\n",
				fixtureLogsSection, fixtureMain, "2 different --region values"},
			{"server logger to stderr fails", units, fixtureCI, fixtureLogsSection,
				mutate(t, fixtureMain, "setupLogger(cfg.AppEnv, os.Stdout)", "setupLogger(cfg.AppEnv, os.Stderr)"),
				"does not call setupLogger(cfg.AppEnv, os.Stdout)"},
			{"migrate logger to stderr fails", units, fixtureCI, fixtureLogsSection,
				mutate(t, fixtureMain, "os.LookupEnv, os.Stdout)", "os.LookupEnv, os.Stderr)"),
				"does not call runMigrate(context.Background(), os.LookupEnv, os.Stdout)"},
			{"stdout call only in a comment fails", units, fixtureCI, fixtureLogsSection,
				"\t// setupLogger(cfg.AppEnv, os.Stdout)\n\tsetupLogger(cfg.AppEnv, os.Stderr)\n" +
					"\tos.Exit(runMigrate(context.Background(), os.LookupEnv, os.Stderr))\n",
				"does not call setupLogger(cfg.AppEnv, os.Stdout)"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				problems := checkLogPlace(tc.units, tc.ci, tc.readme, tc.mainGo)
				if tc.problem == "" {
					if len(problems) > 0 {
						t.Errorf("want no problems, got:\n%s", strings.Join(problems, "\n"))
					}
					return
				}
				for _, p := range problems {
					if strings.Contains(p, tc.problem) {
						return
					}
				}
				t.Errorf("no problem contains %q; got %q", tc.problem, problems)
			})
		}
	})

	t.Run("UnreadableUnitFails", func(t *testing.T) {
		noName := strings.Replace(fixtureService, "metadata:\n  name: chorus\n", "metadata:\n", 1)
		noProject := strings.Replace(fixtureJob, "serviceAccountName: cloud-run-deployer@softsrv-206519.iam.gserviceaccount.com", "serviceAccountName: none", 1)
		noKind := strings.Replace(fixtureService, "kind: Service\n", "", 1)
		tests := []struct {
			name    string
			file    string
			content string
			problem string
		}{
			{"unit with no metadata name", "deploy/service.yaml", noName, "no top-level metadata.name"},
			{"unit with no project", "deploy/migrate-job.yaml", noProject, "exactly one project"},
			{"file with no kind", "deploy/service.yaml", noKind, "no top-level kind"},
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
		t.Run("other kinds are skipped", func(t *testing.T) {
			units, problems := collectDeployUnits(map[string]string{"deploy/config.yaml": "kind: ConfigMap\nmetadata:\n  name: x\n"})
			if len(units) != 0 || len(problems) != 0 {
				t.Errorf("units %v problems %q, want none", units, problems)
			}
		})
	})
}
