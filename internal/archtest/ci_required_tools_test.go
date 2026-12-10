package archtest

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type ciRequiredTool struct {
	name, consumer, prerequisite string
	providers                    []string
	pins                         []ciMakePin
}

type ciMakePin struct {
	name, operator string
	value          *regexp.Regexp
}

var ciRequiredTools = []ciRequiredTool{
	{
		name: "yq", consumer: "test-ci-scripts", prerequisite: "yq-check",
		providers: []string{"yq-check", "yq-install"},
		pins: []ciMakePin{
			{"YQ_VERSION", "?=", regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)},
			{"YQ_SHA256_linux_amd64", ":=", ciSHA256},
			{"YQ_SHA256_linux_arm64", ":=", ciSHA256},
			{"YQ_SHA256_darwin_amd64", ":=", ciSHA256},
			{"YQ_SHA256_darwin_arm64", ":=", ciSHA256},
		},
	},
}

var (
	ciSHA256         = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	ciMakeAssignment = regexp.MustCompile(`^([^\s:=!?+]+)\s*(:::=|::=|:=|\?=|\+=|!=|=)\s*(.*)$`)
)

type ciMakeRule struct {
	prerequisites string
	hasRecipe     bool
}

// parseCIMakeDeclarations reads explicit rules and assignments for the
// architecture guards, not arbitrary Make semantics. forbidden records
// declarations that cannot count as literal, unconditional definitions.
func parseCIMakeDeclarations(text string) (rules map[string][]ciMakeRule, assignments map[string][][]string, forbidden map[string]bool) {
	assignments = map[string][][]string{}
	forbidden = map[string]bool{}
	rules = map[string][]ciMakeRule{}
	var targets []string
	defineDepth, conditionalDepth := 0, 0
	for _, physical := range strings.Split(strings.ReplaceAll(text, "\\\n", " "), "\n") {
		if strings.HasPrefix(physical, "\t") {
			cmd := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(physical), "@+-"))
			if cmd != "" && !strings.HasPrefix(cmd, "#") {
				for _, target := range targets {
					entries := rules[target]
					entries[len(entries)-1].hasRecipe = true
				}
			}
			continue
		}
		line, _, _ := strings.Cut(physical, "#")
		line = strings.TrimLeft(line, " \t")
		if strings.TrimSpace(line) == "" {
			continue // blank lines and comments do not end a recipe
		}
		targets = nil
		fields := strings.Fields(line)
		modified := false
		for len(fields) > 1 && (fields[0] == "override" || fields[0] == "export" || fields[0] == "private") {
			line = strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
			fields = fields[1:]
			modified = true
		}
		switch fields[0] {
		case "define":
			if defineDepth == 0 && len(fields) > 1 {
				forbidden[fields[1]] = true
			}
			defineDepth++
			continue
		case "endef":
			defineDepth--
			continue
		}
		if defineDepth != 0 {
			continue
		}
		switch fields[0] {
		case "ifeq", "ifneq", "ifdef", "ifndef":
			conditionalDepth++
			continue
		case "endif":
			conditionalDepth--
			continue
		case "undefine":
			if len(fields) > 1 {
				forbidden[fields[1]] = true
			}
			continue
		}
		if a := ciMakeAssignment.FindStringSubmatch(line); a != nil {
			assignments[a[1]] = append(assignments[a[1]], a)
			forbidden[a[1]] = forbidden[a[1]] || modified || conditionalDepth != 0
			continue
		}
		lhs, rhs, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		prereqs, inline, _ := strings.Cut(rhs, ";")
		assignment := strings.TrimSpace(prereqs)
		for _, word := range strings.Fields(assignment) {
			if word != "override" && word != "export" && word != "private" {
				break
			}
			assignment = strings.TrimSpace(strings.TrimPrefix(assignment, word))
		}
		if a := ciMakeAssignment.FindStringSubmatch(assignment); a != nil {
			forbidden[a[1]] = true // target-specific assignment
		}
		targets = strings.Fields(lhs)
		cmd := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(inline), "@+-"))
		for _, target := range targets {
			if conditionalDepth != 0 || strings.HasPrefix(rhs, ":") || len(targets) != 1 {
				forbidden[target] = true
			}
			rules[target] = append(rules[target], ciMakeRule{prereqs, cmd != ""})
		}
	}
	return rules, assignments, forbidden
}

// Pins and rules are checked here; installer tests separately exercise the
// actual recipe behavior.
func checkCIRequiredTools(text string) error {
	rules, assignments, forbidden := parseCIMakeDeclarations(text)
	for _, tool := range ciRequiredTools {
		consumer := rules[tool.consumer]
		if len(consumer) != 1 || forbidden[tool.consumer] || !ciNormalPrerequisite(consumer[0].prerequisites, tool.prerequisite) {
			return fmt.Errorf("Makefile: %s must list %s as a direct prerequisite (provides %s)", tool.consumer, tool.prerequisite, tool.name)
		}
		for _, target := range tool.providers {
			entries := rules[target]
			if len(entries) != 1 || forbidden[target] || !entries[0].hasRecipe {
				return fmt.Errorf("Makefile: %s needs one explicit rule with a recipe (provides %s)", target, tool.name)
			}
		}
		for _, pin := range tool.pins {
			values := assignments[pin.name]
			if len(values) != 1 || forbidden[pin.name] || values[0][2] != pin.operator || !pin.value.MatchString(values[0][3]) {
				return fmt.Errorf("Makefile: %s needs one literal %s declaration matching %s", pin.name, pin.operator, pin.value)
			}
		}
	}
	return nil
}

func ciNormalPrerequisite(prerequisites, target string) bool {
	normal, _, _ := strings.Cut(prerequisites, "|")
	for _, prerequisite := range strings.Fields(normal) {
		if prerequisite == target {
			return true
		}
	}
	return false
}

func TestCIRequiredTools(t *testing.T) {
	root, _ := moduleRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	t.Run("checkout", func(t *testing.T) {
		if err := checkCIRequiredTools(text); err != nil {
			t.Fatal(err)
		}
	})
	type mutation struct{ name, before, after, want string }
	tests := []mutation{
		{"missing direct prerequisite", "test-ci-scripts: yq-check", "test-ci-scripts: ci-deps\nci-deps: yq-check", "test-ci-scripts must list yq-check"},
		{"prerequisite only in comment", "test-ci-scripts: yq-check", "test-ci-scripts: # yq-check", "test-ci-scripts must list yq-check"},
	}
	for _, tool := range ciRequiredTools {
		for _, target := range tool.providers {
			pattern := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(target) + `:\n(?:^\t[^\n]*\n)+`)
			before := pattern.FindString(text)
			tests = append(tests,
				mutation{target + "/missing", before, "", target + " needs one explicit rule"},
				mutation{target + "/comment only", before, target + ":\n\t@# not a recipe\n", target + " needs one explicit rule"},
			)
		}
		for _, pin := range tool.pins {
			before := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(pin.name) + ` .*$`).FindString(text)
			tests = append(tests,
				mutation{pin.name + "/missing", before, "# " + before, pin.name},
				mutation{pin.name + "/ambiguous", before, before + "\n" + before, pin.name},
				mutation{pin.name + "/nonliteral", before, pin.name + " " + pin.operator + " $(OTHER)", pin.name},
				mutation{pin.name + "/invalid literal", before, pin.name + " " + pin.operator + " 1234", pin.name},
			)
		}
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			changed := ciReplace(t, text, tc.before, tc.after)
			if err := checkCIRequiredTools(changed); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected rejection containing %q, got %v", tc.want, err)
			}
		})
	}
}
