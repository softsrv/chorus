package archtest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	mdast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"gopkg.in/yaml.v3"
)

const (
	topologyManifest = "deploy/service.yaml"
	topologyPath     = "spec.template.metadata.annotations"
	topologyMinKey   = "autoscaling.knative.dev/minScale"
	topologyMaxKey   = "autoscaling.knative.dev/maxScale"
	topologyCPUKey   = "run.googleapis.com/cpu-throttling"
	topologyLabel    = "Cloud Run topology:"
)

type docTopologySection struct {
	file, heading string
	level         int
}

var topologySections = [...]docTopologySection{
	{"README.md", "Deploying (Cloud Run)", 2},
	{"CLAUDE.md", "Middleware chain (outermost → innermost)", 3},
}

// topologyMapping accepts ordinary string keys only, with neither YAML merge
// keys nor duplicate keys (including differently quoted copies of a key).
// Validate each mapping on the lookup path, not unrelated manifest subtrees.
func topologyMapping(node *yaml.Node, path string) (map[string]*yaml.Node, error) {
	if node.Kind != yaml.MappingNode || node.Style&yaml.TaggedStyle != 0 {
		return nil, fmt.Errorf("%s: want an untagged mapping", path)
	}
	fields := make(map[string]*yaml.Node, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || key.Style&yaml.TaggedStyle != 0 {
			return nil, fmt.Errorf("%s: unsupported mapping key %q at line %d", path, key.Value, key.Line)
		}
		if _, exists := fields[key.Value]; exists {
			return nil, fmt.Errorf("%s.%s: duplicate key at line %d", path, key.Value, key.Line)
		}
		fields[key.Value] = node.Content[i+1]
	}
	return fields, nil
}

var topologyDecimal = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

func topologyDeclaration(src []byte) (string, error) {
	dec := yaml.NewDecoder(bytes.NewReader(src))
	var doc, extra yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return "", fmt.Errorf("%s: read YAML document: %w", topologyManifest, err)
	}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return "", fmt.Errorf("%s: after first YAML document: %w", topologyManifest, err)
		}
		return "", fmt.Errorf("%s: expected a single YAML document", topologyManifest)
	}

	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return "", fmt.Errorf("%s: expected a YAML document with a root mapping", topologyManifest)
	}
	path, node := topologyManifest, doc.Content[0]
	for i, key := range strings.Split(topologyPath, ".") {
		fields, err := topologyMapping(node, path)
		if err != nil {
			return "", err
		}
		if i == 0 {
			path += ": " + key
		} else {
			path += "." + key
		}
		node = fields[key]
		if node == nil {
			return "", fmt.Errorf("%s: missing mapping", path)
		}
	}
	fields, err := topologyMapping(node, path)
	if err != nil {
		return "", err
	}

	value := func(key string) (string, error) {
		v := fields[key]
		if v == nil {
			return "", fmt.Errorf("%s.%s: missing annotation", path, key)
		}
		// Cloud Run annotations are string values. Accept plain and quoted
		// string scalars, but not explicit tags, aliases, or block strings.
		if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!str" ||
			v.Style & ^(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 {
			return "", fmt.Errorf("%s.%s: want a plain or quoted string scalar", path, key)
		}
		return v.Value, nil
	}
	scale := func(key string) (int, error) {
		s, err := value(key)
		if err != nil {
			return 0, err
		}
		n, err := strconv.Atoi(s)
		if err != nil || !topologyDecimal.MatchString(s) {
			return 0, fmt.Errorf("%s.%s: want a nonnegative decimal scale, got %q", path, key, s)
		}
		return n, nil
	}
	minScale, err := scale(topologyMinKey)
	if err != nil {
		return "", err
	}
	maxScale, err := scale(topologyMaxKey)
	if err != nil {
		return "", err
	}
	if maxScale == 0 || minScale > maxScale {
		return "", fmt.Errorf("%s.%s: must be positive and at least %s", path, topologyMaxKey, topologyMinKey)
	}
	cpu, err := value(topologyCPUKey)
	if err != nil {
		return "", err
	}
	if cpu != "true" && cpu != "false" {
		return "", fmt.Errorf("%s.%s: want true or false, got %q", path, topologyCPUKey, cpu)
	}
	return fmt.Sprintf("%s `minScale=%d`, `maxScale=%d`, `cpu-throttling=%s`.", topologyLabel, minScale, maxScale, cpu), nil
}

// Scope: inline prose in the direct section blocks before the next heading,
// including inline code. Match counts before instance/replica (with optional
// deployment adjectives), adjacent budget multipliers, and explicit settings.
// This is not a natural-language check: it does not infer counts from ordinals
// or from prose without an instance, replica, or budget noun.
const (
	topologyNumber     = `(?:[0-9]+|zero|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|thirteen|fourteen|fifteen|sixteen|seventeen|eighteen|nineteen|twenty|thirty|forty|fifty|sixty|seventy|eighty|ninety|hundred|thousand|million)`
	topologySeparator  = `[\s\p{Z}\p{Pd}]+`
	topologyModifier   = `(?:always-on|active|concurrent|running|warm|idle|maximum|minimum)`
	topologyUnit       = `(?:instances?|replicas?)`
	topologyMultiplier = `(?:(?:once|twice|thrice|double|triple|quadruple)|` + topologyNumber + `(?:\s*[x×]|` + topologySeparator + `times))`
)

var topologyLiteralCount = regexp.MustCompile(`(?i)\b(?:` +
	`(?:` + topologyNumber + `|single|multiple|` + topologyMultiplier + `)` + topologySeparator + `(?:` + topologyModifier + topologySeparator + `)*` + topologyUnit + `\b|` +
	topologyMultiplier + topologySeparator + `(?:(?:the|its|configured|per-instance|rate(?:[- ]limit)?|limiter)` + topologySeparator + `)*budgets?\b|` +
	`budgets?(?:\s+(?:is|are)\s+|\s*[:=]\s*)` + topologyMultiplier + `(?:\b|$|[[:punct:]\s])|` +
	`(?:minScale|maxScale)\s*[:=]\s*[0-9]+\b|cpu-throttling\s*[:=]\s*(?:true|false)\b)`)

func (section docTopologySection) check(src []byte, want string) error {
	doc := goldmark.New().Parser().Parse(text.NewReader(src))
	where := fmt.Sprintf("%s: %s", section.file, section.heading)
	var heading mdast.Node
	for block := doc.FirstChild(); block != nil; block = block.NextSibling() {
		if h, ok := block.(*mdast.Heading); ok && h.Level == section.level && inlineText(h, src) == section.heading {
			if heading != nil {
				return fmt.Errorf("%s: duplicate heading", where)
			}
			heading = h
		}
	}
	if heading == nil {
		return fmt.Errorf("%s: missing heading", where)
	}

	found := false
	for block := heading.NextSibling(); block != nil && block.Kind() != mdast.KindHeading; block = block.NextSibling() {
		tokens, err := inlineTokens(block, src)
		if err != nil {
			return fmt.Errorf("%s: read Markdown: %w", where, err)
		}
		var visible strings.Builder
		for _, token := range tokens {
			visible.WriteString(token.value)
		}
		prose := visible.String()
		if !strings.Contains(strings.ToLower(prose), strings.ToLower(topologyLabel)) {
			if literal := topologyLiteralCount.FindString(prose); literal != "" {
				return fmt.Errorf("%s: literal topology count or multiplier %q outside the %s declaration; refer to minScale or maxScale instead", where, literal, topologyLabel)
			}
			continue
		}
		if found {
			return fmt.Errorf("%s: duplicate %s declaration", where, topologyLabel)
		}
		paragraph, ok := block.(*mdast.Paragraph)
		if ok && paragraph.Lines().Len() == 1 {
			line := paragraph.Lines().At(0)
			if strings.TrimSpace(string(line.Value(src))) == want {
				found = true
				continue
			}
		}
		return fmt.Errorf("%s: want standalone declaration %q (from %s)", where, want, topologyManifest)
	}
	if !found {
		return fmt.Errorf("%s: missing %s declaration", where, topologyLabel)
	}
	return nil
}

func checkDocTopology(manifest, readme, claude []byte) error {
	want, err := topologyDeclaration(manifest)
	if err != nil {
		return err
	}
	for i, src := range [2][]byte{readme, claude} {
		if err := topologySections[i].check(src, want); err != nil {
			return err
		}
	}
	return nil
}

const topologyFixtureManifest = `spec:
  template:
    metadata:
      annotations:
        autoscaling.knative.dev/minScale: "1"
        autoscaling.knative.dev/maxScale: "3"
        run.googleapis.com/cpu-throttling: "false"
`

const topologyFixtureDeclaration = "Cloud Run topology: `minScale=1`, `maxScale=3`, `cpu-throttling=false`."

func topologyFixtureDoc(i int, content string) []byte {
	section := topologySections[i]
	return []byte(strings.Repeat("#", section.level) + " " + section.heading + "\n\n" + content + "\n")
}

func TestDocTopologyDeclared(t *testing.T) {
	t.Run("checked-in files", func(t *testing.T) {
		root, _ := moduleRoot(t)
		read := func(file string) []byte {
			t.Helper()
			data, err := os.ReadFile(filepath.Join(root, file))
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
		if err := checkDocTopology(read(topologyManifest), read("README.md"), read("CLAUDE.md")); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("synchronized change and drift", func(t *testing.T) {
		manifest := []byte(topologyFixtureManifest)
		readme := topologyFixtureDoc(0, topologyFixtureDeclaration)
		claude := topologyFixtureDoc(1, topologyFixtureDeclaration)
		if err := checkDocTopology(manifest, readme, claude); err != nil {
			t.Fatalf("different synchronized values: %v", err)
		}
		for _, tt := range []struct {
			name, file, from, to string
			input                int // 0: manifest, 1: README, 2: CLAUDE
		}{
			{"manifest maxScale", "README.md", `maxScale: "3"`, `maxScale: "4"`, 0},
			{"README minScale", "README.md", "minScale=1", "minScale=0", 1},
			{"CLAUDE CPU", "CLAUDE.md", "cpu-throttling=false", "cpu-throttling=true", 2},
		} {
			t.Run(tt.name, func(t *testing.T) {
				inputs := [3][]byte{manifest, readme, claude}
				inputs[tt.input] = bytes.Replace(inputs[tt.input], []byte(tt.from), []byte(tt.to), 1)
				err := checkDocTopology(inputs[0], inputs[1], inputs[2])
				if err == nil || !strings.Contains(err.Error(), tt.file) {
					t.Fatalf("want drift in %s, got %v", tt.file, err)
				}
			})
		}
	})

	t.Run("invalid manifest", func(t *testing.T) {
		for _, tt := range []struct {
			name, from, to, want string
		}{
			{"empty document", topologyFixtureManifest, "", "YAML document"},
			{"extra document", topologyFixtureManifest, topologyFixtureManifest + "---\n{}\n", "single YAML document"},
			{"malformed YAML", `maxScale: "3"`, "maxScale: [", "YAML"},
			{"missing branch", "template:", "other:", "spec.template"},
			{"non-mapping branch", topologyFixtureManifest, "spec:\n  template:\n    metadata: [annotations]\n", "spec.template.metadata: want an untagged mapping"},
			{"duplicate spec", "spec:", "spec: {}\n'spec':", "spec: duplicate key"},
			{"duplicate template", "template:", "template: {}\n  template:", "spec.template: duplicate key"},
			{"duplicate metadata", "metadata:", "metadata: {}\n    metadata:", "spec.template.metadata: duplicate key"},
			{"duplicate annotations", "annotations:", "annotations: {}\n      annotations:", topologyPath + ": duplicate key"},
			{"equal duplicate maxScale", `maxScale: "3"`, "maxScale: \"3\"\n        'autoscaling.knative.dev/maxScale': \"3\"", topologyMaxKey + ": duplicate key"},
			{"missing minScale", topologyMinKey + `: "1"`, "# removed minScale", topologyMinKey + ": missing annotation"},
			{"missing maxScale", topologyMaxKey + `: "3"`, "# removed maxScale", topologyMaxKey + ": missing annotation"},
			{"missing CPU setting", topologyCPUKey + `: "false"`, "# removed CPU setting", topologyCPUKey + ": missing annotation"},
			{"tagged maxScale", `maxScale: "3"`, `maxScale: !!str "3"`, topologyMaxKey},
			{"non-string maxScale", `maxScale: "3"`, `maxScale: 3`, topologyMaxKey},
			{"block scalar CPU", `cpu-throttling: "false"`, "cpu-throttling: |-\n          false", topologyCPUKey},
			{"alias minScale", topologyMinKey + `: "1"`, "other: &scale \"1\"\n        " + topologyMinKey + ": *scale", topologyMinKey},
			{"merge key", "annotations:", "annotations:\n        <<: {}", topologyPath + ": unsupported mapping key"},
			{"invalid minScale", `minScale: "1"`, `minScale: "-1"`, topologyMinKey},
			{"inverted range", `maxScale: "3"`, `maxScale: "0"`, topologyMaxKey},
			{"invalid CPU setting", `cpu-throttling: "false"`, `cpu-throttling: "off"`, topologyCPUKey},
		} {
			t.Run(tt.name, func(t *testing.T) {
				manifest := strings.Replace(topologyFixtureManifest, tt.from, tt.to, 1)
				err := checkDocTopology([]byte(manifest), topologyFixtureDoc(0, topologyFixtureDeclaration), topologyFixtureDoc(1, topologyFixtureDeclaration))
				if err == nil || !strings.Contains(err.Error(), topologyManifest) || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("want %s diagnostic containing %q, got %v", topologyManifest, tt.want, err)
				}
			})
		}
	})

	t.Run("invalid declarations", func(t *testing.T) {
		for i, section := range topologySections {
			for _, tt := range []struct {
				name, content, want string
			}{
				{"missing heading", "", "missing heading"},
				{"duplicate heading", topologyFixtureDeclaration + "\n\n" + strings.Repeat("#", section.level) + " " + section.heading, "duplicate heading"},
				{"missing declaration", "Ordinary prose.", "missing " + topologyLabel},
				{"nested heading", "#### Nested\n\n" + topologyFixtureDeclaration, "missing " + topologyLabel},
				{"duplicate declaration", topologyFixtureDeclaration + "\n\n" + topologyFixtureDeclaration, "duplicate " + topologyLabel},
				{"not standalone", topologyFixtureDeclaration + " This is additional prose.", "standalone declaration"},
				{"not a direct paragraph", "> " + topologyFixtureDeclaration, "standalone declaration"},
				{"missing code spans", strings.ReplaceAll(topologyFixtureDeclaration, "`", ""), "standalone declaration"},
			} {
				t.Run(section.file+"/"+tt.name, func(t *testing.T) {
					docs := [2][]byte{topologyFixtureDoc(0, topologyFixtureDeclaration), topologyFixtureDoc(1, topologyFixtureDeclaration)}
					docs[i] = topologyFixtureDoc(i, tt.content)
					if tt.content == "" {
						docs[i] = []byte(topologyFixtureDeclaration)
					}
					err := checkDocTopology([]byte(topologyFixtureManifest), docs[0], docs[1])
					if err == nil || !strings.Contains(err.Error(), section.file+": "+section.heading) || !strings.Contains(err.Error(), tt.want) {
						t.Fatalf("want %s diagnostic containing %q, got %v", section.file, tt.want, err)
					}
				})
			}
		}
	})

	t.Run("literal restatements", func(t *testing.T) {
		for i, section := range topologySections {
			for _, tt := range []struct {
				name, prose, literal string
			}{
				{"numeric range", "Cloud Run scales from 0 to 2 instances.", "2 instances"},
				{"original wording", "The service runs exactly one always-on instance.", "one always-on instance"},
				{"replicas", "Share storage before running more than one replica.", "one replica"},
				{"hyphenated", "This is a TWO-REPLICA policy.", "TWO-REPLICA"},
				{"inline markup", "The service runs **two**\n`instances`.", "two instances"},
				{"list prose", "- Policy: two instances.", "two instances"},
				{"budget word", "A client can get twice the configured budget.", "twice the configured budget"},
				{"budget numbered", "A client can get 2× the per-instance budget.", "2× the per-instance budget"},
				{"budget ascii", "A client can get 2x the rate-limit budget.", "2x the rate-limit budget"},
				{"budget times", "A client can get two times the limiter budget.", "two times the limiter budget"},
				{"budget suffix", "The budget is double.", "budget is double"},
				{"scale setting", "The fast path assumes `maxScale=2`.", "maxScale=2"},
				{"CPU setting", "Cleanup assumes `cpu-throttling=true`.", "cpu-throttling=true"},
				{"unrelated numbers and symbolic budget", "Body size: 64 KiB; the limiter is 300 req/min per IP. A client can get `maxScale` times the per-instance budget.", ""},
				{"later section", "#### Different section\n\nAn example with two instances.", ""},
			} {
				t.Run(section.file+"/"+tt.name, func(t *testing.T) {
					docs := [2][]byte{topologyFixtureDoc(0, topologyFixtureDeclaration), topologyFixtureDoc(1, topologyFixtureDeclaration)}
					docs[i] = topologyFixtureDoc(i, topologyFixtureDeclaration+"\n\n"+tt.prose)
					err := checkDocTopology([]byte(topologyFixtureManifest), docs[0], docs[1])
					if tt.literal == "" {
						if err != nil {
							t.Fatal(err)
						}
					} else if err == nil || !strings.Contains(err.Error(), section.file+": "+section.heading) || !strings.Contains(err.Error(), fmt.Sprintf("literal topology count or multiplier %q", tt.literal)) {
						t.Fatalf("want %s diagnostic identifying %q, got %v", section.file, tt.literal, err)
					}
				})
			}
		}
	})
}
