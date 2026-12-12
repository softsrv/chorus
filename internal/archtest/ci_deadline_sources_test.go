package archtest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
	"mvdan.cc/sh/v3/syntax"
)

var deadlineDownloader = regexp.MustCompile(`(?i)\b(?:curl|wget|yq_curl)\b`)
var deadlineShellShebang = regexp.MustCompile(`(?:^|[/ \t])(?:sh|bash|dash|ash|ksh|zsh|fish|csh|tcsh)(?:$|[ \t\r])`)

func deadlineCheckSources(root string, paths []string, docs map[string]*yaml.Node) error {
	for _, path := range paths {
		if err := deadlineYAMLSource(path, docs[path]); err != nil {
			return err
		}
	}
	dockerfiles, _, err := pinInventory(root)
	if err != nil {
		return err
	}
	tracked, err := pinTrackedPaths(root)
	if err != nil {
		return err
	}
	for _, path := range tracked {
		if path == "" || docs[path] != nil {
			continue
		}
		if err := deadlineCheckTracked(root, path, dockerfiles[path]); err != nil {
			return err
		}
	}
	return nil
}

func deadlineCheckTracked(root, path string, dockerfile bool) error {
	name := filepath.Base(path)
	ext := filepath.Ext(name)
	makefile := name == "Makefile" || name == "makefile" || name == "GNUmakefile" || ext == ".mk"
	// A locally deleted workflow is absent from readCIWorkflows, but is
	// still a known source if it is present in the index.
	workflow := filepath.Dir(path) == filepath.Join(".github", "workflows") && (ext == ".yml" || ext == ".yaml")
	action := name == "action.yml" || name == "action.yaml"
	shell := ext != "" && strings.Contains("|.sh|.bash|.dash|.ash|.ksh|.zsh|.fish|.csh|.tcsh|", "|"+ext+"|")
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		if !dockerfile && !makefile && !workflow && !action && !shell && errors.Is(err, os.ErrNotExist) {
			return nil // An optional shebang probe has no file to inspect.
		}
		return err
	}
	text := string(data)
	switch {
	case dockerfile:
		return deadlineDockerSource(path, text)
	case makefile:
		return deadlineMakeSource(path, text)
	case workflow || action:
		doc, err := pinYAML(path, data)
		if err != nil {
			return err
		}
		return deadlineYAMLSource(path, doc)
	case shell || deadlineHasShellShebang(text):
		return deadlineShell(path, 1, text, deadlinePlain)
	}
	return nil
}

func deadlineHasShellShebang(text string) bool {
	first, _, _ := strings.Cut(text, "\n")
	return strings.HasPrefix(first, "#!") && deadlineShellShebang.MatchString(first[2:])
}

func deadlineBinding(path string, line int, text string) error {
	if hit := deadlineDownloader.FindString(text); hit != "" {
		return fmt.Errorf("%s:%d: unclassified downloader occurrence %q outside a shell command", path, line, hit)
	}
	if deadlineComposeText.MatchString(text) && deadlineComposeWaitText.MatchString(text) {
		return fmt.Errorf("%s:%d: unclassified Compose readiness wait outside a shell command", path, line)
	}
	return nil
}

func deadlineYAMLSource(path string, doc *yaml.Node) error {
	// Only run values on actual workflow/composite steps are shell programs.
	shell := map[*yaml.Node]bool{}
	markSteps := func(steps *yaml.Node) {
		if steps == nil || steps.Kind != yaml.SequenceNode {
			return
		}
		for _, step := range steps.Content {
			if run := pinField(step, "run"); run != nil && run.Tag == "!!str" {
				shell[run] = true
			}
		}
	}
	if jobs := pinField(doc, "jobs"); jobs != nil && jobs.Kind == yaml.MappingNode {
		for i := 1; i < len(jobs.Content); i += 2 {
			markSteps(pinField(jobs.Content[i], "steps"))
		}
	}
	if runs := pinField(doc, "runs"); pinString(pinField(runs, "using")) == "composite" {
		markSteps(pinField(runs, "steps"))
	}
	var check func(*yaml.Node) error
	check = func(n *yaml.Node) error {
		if err := deadlineBinding(path, n.Line, n.HeadComment+n.LineComment+n.FootComment); err != nil {
			return err
		}
		if shell[n] {
			return deadlineShell(path, n.Line, n.Value, deadlineActions)
		}
		if err := deadlineBinding(path, n.Line, n.Value); err != nil {
			return err
		}
		for _, child := range n.Content {
			if err := check(child); err != nil {
				return err
			}
		}
		return nil
	}
	return check(doc)
}

func deadlineDockerSource(path, text string) error {
	var pending string
	start := 1
	for i, physical := range strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n") {
		line := strings.TrimSpace(physical)
		if strings.HasPrefix(line, "#") {
			if err := deadlineBinding(path, i+1, line); err != nil {
				return err
			}
			continue
		}
		if line == "" {
			continue
		}
		if pending == "" {
			start = i + 1
		}
		if part, more := strings.CutSuffix(strings.TrimRight(physical, " \t\r"), `\`); more {
			pending += part
			continue
		}
		if err := deadlineDockerInstruction(path, start, pending+physical); err != nil {
			return err
		}
		pending = ""
	}
	if pending != "" {
		return deadlineBinding(path, start, pending)
	}
	return nil
}

// A RUN option has a literal name and an optional value in the same token.
// Quoted pieces may include spaces; an unquoted shell operator is not an
// option value. Leave unsupported option spellings to the existing checks.
var deadlineDockerRunOption = regexp.MustCompile(`^--[A-Za-z0-9][A-Za-z0-9-]*(?:=(?:[^ \t\r\n'";&|<>()\\]|'[^']*'|"[^"\\]*")*)?(?:[ \t\r\n]+|$)`)

func deadlineDockerInstruction(path string, start int, text string) error {
	text = strings.TrimSpace(text)
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return nil
	}
	op := strings.ToUpper(fields[0])
	args := strings.TrimSpace(text[len(fields[0]):])
	if op == "RUN" {
		for option := deadlineDockerRunOption.FindString(args); option != ""; option = deadlineDockerRunOption.FindString(args) {
			if err := deadlineBinding(path, start, option); err != nil {
				return err
			}
			args = args[len(option):]
		}
	}
	switch op {
	case "RUN", "CMD", "ENTRYPOINT":
		if !strings.HasPrefix(args, "[") {
			return deadlineShell(path, start, args, deadlineDocker)
		}
	}
	return deadlineBinding(path, start, text)
}

func deadlineMakeSource(path, text string) error {
	var pending string
	start, defines := 1, 0
	for i, physical := range strings.Split(text, "\n") {
		physical = strings.TrimSuffix(physical, "\r")
		if pending == "" {
			start = i + 1
		}
		if strings.HasSuffix(physical, `\`) {
			pending += physical + "\n"
			continue
		}
		line := pending + physical
		pending = ""
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "define ") || strings.HasPrefix(trimmed, "override define ") {
			defines++
		}
		if trimmed == "endef" {
			defines--
		}
		if defines == 0 && strings.HasPrefix(line, "\t") {
			recipe := strings.TrimLeft(strings.TrimLeft(line, "\t "), "@+-")
			if err := deadlineShell(path, start, recipe, deadlineMake); err != nil {
				return err
			}
		} else if path != "Makefile" || trimmed != "YQ_CURL ?= curl" {
			if err := deadlineBinding(path, start, line); err != nil {
				return err
			}
		}
	}
	return deadlineBinding(path, start, pending)
}

type deadlineDialect int

const (
	deadlinePlain deadlineDialect = iota
	deadlineActions
	deadlineDocker
	deadlineMake
)

var deadlineActionsExpr = regexp.MustCompile(`\$\{\{[^\n]*?\}\}`)

func deadlineCandidate(source string) bool {
	return deadlineDownloader.MatchString(source) || deadlineComposeText.MatchString(source) || deadlineComposeWaitText.MatchString(source)
}

func deadlineShell(path string, line int, source string, dialect deadlineDialect) error {
	if dialect == deadlineActions {
		// Preserve and reject downloader text inside an expression before
		// replacing it with a nonliteral shell parameter for parsing.
		for _, expr := range deadlineActionsExpr.FindAllString(source, -1) {
			if err := deadlineBinding(path, line, expr); err != nil {
				return err
			}
		}
		source = deadlineActionsExpr.ReplaceAllString(source, `$${deadline_actions_expression}`)
	}
	if !deadlineCandidate(source) {
		return nil
	}
	if dialect == deadlineMake {
		var err error
		source, err = deadlineMakeShell(path, line, source)
		if err != nil {
			return err
		}
	}
	program, err := syntax.NewParser().Parse(strings.NewReader(source), path)
	if err != nil {
		return fmt.Errorf("%s:%d: cannot classify downloader shell text: %w", path, line, err)
	}
	approved := map[int]bool{}
	var callErr error
	syntax.Walk(program, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || callErr != nil {
			return callErr == nil
		}
		for _, binding := range call.Assigns {
			text := source[binding.Pos().Offset():binding.End().Offset()]
			if err := deadlineBinding(path, line+int(binding.Pos().Line())-1, text); err != nil {
				callErr = err
				return false
			}
		}
		if len(call.Args) == 0 {
			return true
		}
		head := deadlineRawWord(source, call.Args[0])
		if err := deadlineCompose(source, call); err != nil {
			callErr = fmt.Errorf("%s:%d: %w", path, line+int(call.Pos().Line())-1, err)
			return false
		}
		switch {
		case head == "curl" || (dialect == deadlineMake && path == "Makefile" && head == "$(YQ_CURL)"):
			if !deadlineCurl(source, call) {
				callErr = fmt.Errorf("%s:%d: curl requires approved flags and literal total/connect timeouts (1–120s / 1–10s)", path, line+int(call.Pos().Line())-1)
				return false
			}
			offset := int(call.Args[0].Pos().Offset())
			if head != "curl" {
				offset += 2 // the literal $( or ${ introducing the Make variable
			}
			approved[offset] = true
		case dialect == deadlineDocker && head == "apk" && len(call.Args) == 5 && len(call.Assigns) == 0:
			if call.Args[1].Lit() == "add" && call.Args[2].Lit() == "--no-cache" && call.Args[3].Lit() == "curl" && call.Args[4].Lit() == "libstdc++" {
				approved[int(call.Args[3].Pos().Offset())] = true
			}
		}
		return true
	})
	if callErr != nil {
		return callErr
	}
	for _, hit := range deadlineDownloader.FindAllStringIndex(source, -1) {
		if !approved[hit[0]] {
			return fmt.Errorf("%s:%d: unclassified downloader occurrence %q", path, line+strings.Count(source[:hit[0]], "\n"), source[hit[0]:hit[1]])
		}
	}
	return nil
}

var deadlineMakeReference = regexp.MustCompile(`\$\([A-Za-z_][A-Za-z_0-9]*\)|\$\{[A-Za-z_][A-Za-z_0-9]*\}`)

func deadlineMakeShell(path string, line int, source string) (string, error) {
	// Keep shell dollars distinct from Make references. Only simple Make
	// references are supported in recipes containing policy candidates.
	const escapedDollar = "${deadline_make_shell_dollar}"
	if strings.Contains(source, escapedDollar) {
		return "", fmt.Errorf("%s:%d: reserved Make adapter marker", path, line)
	}
	source = strings.ReplaceAll(source, "$$", escapedDollar)
	withoutReferences := deadlineMakeReference.ReplaceAllString(source, "")
	if strings.Contains(withoutReferences, "$") {
		return "", fmt.Errorf("%s:%d: unsupported Make expansion in deadline-checked recipe", path, line)
	}
	// Do not confuse a shell command substitution $$(YQ_CURL) with the
	// one checked-in Make downloader binding.
	source = strings.ReplaceAll(source, escapedDollar+"(YQ_CURL)", "$( YQ_CURL)")
	return strings.ReplaceAll(source, escapedDollar, "$"), nil
}

func deadlineRawWord(source string, word *syntax.Word) string {
	return source[word.Pos().Offset():word.End().Offset()]
}

var deadlineCurlURL = regexp.MustCompile(`^https://[A-Za-z0-9._/:-]+(?:\$\{TW_ARCH\}|\$\((?:YQ_VERSION|YQ_PLATFORM|DAISYUI_VERSION)\)|[A-Za-z0-9._/:-])*$`)
var deadlineCurlFile = regexp.MustCompile(`^(?:[A-Za-z0-9_./][A-Za-z0-9_./-]*|"\$(?:tmp|RUNNER_TEMP)[A-Za-z0-9_./-]*")$`)

func deadlineCurl(source string, call *syntax.CallExpr) bool {
	if len(call.Assigns) != 0 || len(call.Args) < 2 || deadlineRawWord(source, call.Args[1]) != "-q" {
		return false
	}
	seen := map[string]bool{"q": true}
	var total, connect int
	url := false
	for i := 2; i < len(call.Args); i++ {
		raw := deadlineRawWord(source, call.Args[i])
		key, value, assigned := strings.Cut(raw, "=")
		switch key {
		case "--max-time", "--connect-timeout":
			if seen[key] {
				return false
			}
			seen[key] = true
			if !assigned {
				i++
				if i >= len(call.Args) {
					return false
				}
				value = deadlineRawWord(source, call.Args[i])
			}
			if key == "--max-time" {
				total, _ = deadlinePositive(value, 120)
			} else {
				connect, _ = deadlinePositive(value, 10)
			}
		default:
			if flags, ok := strings.CutPrefix(raw, "-"); ok {
				if !deadlineCurlFlags(flags, seen) {
					return false
				}
				if strings.HasSuffix(flags, "o") {
					i++
					if i >= len(call.Args) || !deadlineCurlFile.MatchString(deadlineRawWord(source, call.Args[i])) {
						return false
					}
				}
			} else {
				if url || !deadlineCurlURL.MatchString(deadlineUnquote(raw)) {
					return false
				}
				url = true
			}
		}
	}
	return total > 0 && total <= 120 && connect > 0 && connect <= 10 && connect <= total && url && seen["g"] && seen["o"] != seen["O"]
}

func deadlineCurlFlags(flags string, seen map[string]bool) bool {
	for i, flag := range flags {
		if !strings.ContainsRune("gfsSLOo", flag) || seen[string(flag)] || (flag == 'o' && i != len(flags)-1) {
			return false
		}
		seen[string(flag)] = true
	}
	return flags != ""
}

func deadlineUnquote(raw string) string {
	if len(raw) >= 2 && (raw[0] == '\'' || raw[0] == '"') && raw[0] == raw[len(raw)-1] {
		return raw[1 : len(raw)-1]
	}
	return raw
}
