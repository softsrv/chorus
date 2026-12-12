package archtest

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

var deadlineComposeText = regexp.MustCompile(`\b(?:docker|compose)\b`)
var deadlineComposeWaitText = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])--wait\b`)
var deadlineComposeService = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// Close the argument grammar for readiness waits. Other Compose subcommands
// (in particular run with its own trailing command) do not take up's options.
func deadlineCompose(source string, call *syntax.CallExpr) error {
	args := make([]string, 0, len(call.Args))
	waitOption, embedded := false, false
	for _, arg := range call.Args {
		word := deadlineRawWord(source, arg)
		if literal, ok := deadlineComposeLiteral(arg); ok {
			word = literal
		}
		args = append(args, word)
		waitOption = waitOption || strings.HasPrefix(word, "--wait")
		embedded = embedded || (deadlineComposeText.MatchString(word) && deadlineComposeWaitText.MatchString(word))
	}
	if !waitOption && !embedded {
		return nil
	}
	unclassified := errors.New("unclassified Compose readiness wait; use docker compose up with literal options")
	if embedded || filepath.Base(args[0]) == "docker-compose" {
		return unclassified
	}
	if deadlineNonComposeDocker(args) {
		return nil
	}
	if len(args) < 3 || args[0] != "docker" || args[1] != "compose" {
		// Reject a wait behind a command wrapper, path prefix or CLI-wide
		// arguments rather than allowing it outside the approved form.
		if deadlineComposeText.MatchString(strings.Join(args, " ")) {
			return unclassified
		}
		return nil
	}
	switch args[2] {
	case "run", "down", "exec", "logs", "ps", "build", "pull", "start", "stop", "restart", "wait":
		return nil
	case "up":
	default:
		return unclassified
	}

	badTimeout := errors.New("Compose up --wait requires one literal --wait-timeout in 1–60 seconds on the same command")
	seen := map[string]bool{}
	var seconds int
	for i := 3; i < len(args); i++ {
		key, value, equals := strings.Cut(args[i], "=")
		switch key {
		case "--wait", "-d", "--detach", "--build", "--no-build":
			if seen[key] || equals {
				return badTimeout
			}
			seen[key] = true
		case "--wait-timeout":
			if seen[key] {
				return badTimeout
			}
			seen[key] = true
			if !equals {
				i++
				if i >= len(args) {
					return badTimeout
				}
				value = args[i]
			}
			var ok bool
			seconds, ok = deadlinePositive(value, 60)
			if !ok {
				return badTimeout
			}
		default:
			if !deadlineComposeService.MatchString(args[i]) {
				return unclassified
			}
		}
	}
	if !seen["--wait"] || seconds == 0 {
		return badTimeout
	}
	return nil
}

// Only direct, recognized Docker commands own their trailing arguments.
// Leave wrappers, global options and unknown CLI plugins to the fallback.
func deadlineNonComposeDocker(args []string) bool {
	if len(args) < 2 || filepath.Base(args[0]) != "docker" {
		return false
	}
	switch args[1] {
	case "attach", "build", "commit", "container", "context", "cp", "create", "diff",
		"events", "exec", "export", "history", "image", "images", "import", "info", "inspect",
		"kill", "load", "login", "logout", "logs", "manifest", "network", "node", "pause",
		"plugin", "port", "ps", "pull", "push", "rename", "restart", "rm", "rmi", "run",
		"save", "search", "secret", "service", "stack", "start", "stats", "stop", "swarm",
		"system", "tag", "top", "unpause", "update", "version", "volume", "wait":
	default:
		return false
	}
	// A trailing container command can itself name a Compose CLI.
	trailing := args[2:]
	for i, arg := range trailing {
		if strings.ContainsAny(arg, " \t\n") && deadlineComposeText.MatchString(arg) {
			return false
		}
		switch filepath.Base(arg) {
		case "compose", "docker-compose":
			return false
		case "docker":
			if i+1 < len(trailing) && (trailing[i+1] == "compose" || strings.HasPrefix(trailing[i+1], "-")) {
				return false
			}
		}
	}
	return true
}

func deadlineComposeLiteral(word *syntax.Word) (string, bool) {
	static := true
	syntax.Walk(word, func(n syntax.Node) bool {
		switch n := n.(type) {
		case nil, *syntax.Word, *syntax.Lit:
		case *syntax.SglQuoted:
			static = static && !n.Dollar
		case *syntax.DblQuoted:
			static = static && !n.Dollar
		default:
			static = false
		}
		return static
	})
	if !static {
		return "", false
	}
	literal, err := expand.Literal(nil, word)
	return literal, err == nil
}

var deadlineServicesRecipe = regexp.MustCompile(`(?m)^services-up:[ \t]*\r?\n\t([^\r\n]+)`)
var deadlineLocalWait = regexp.MustCompile(`^docker compose up -d --wait --wait-timeout 60 postgres smtp4dev[ \t]*$`)

func deadlineServicesUp(path, source string) error {
	matches := deadlineServicesRecipe.FindAllStringSubmatch(source, 2)
	if len(matches) != 1 || !deadlineLocalWait.MatchString(matches[0][1]) {
		return errors.New(path + ": services-up must declare its 60-second Compose readiness wait")
	}
	return nil
}

func TestCITimeLimitsCompose(t *testing.T) {
	const makefile = "services-up:\n\t"
	const up = "docker compose up -d --wait"
	t.Run("local target keeps its 60-second wait", func(t *testing.T) {
		deadlineWant(t, deadlineServicesUp("Makefile", makefile+up+" --wait-timeout 60 postgres smtp4dev"), "")
		deadlineWant(t, deadlineServicesUp("Makefile", makefile+up+" --wait-timeout 59 postgres smtp4dev"), "60-second Compose readiness wait")
		deadlineWant(t, deadlineServicesUp("Makefile", makefile+"docker compose up -d postgres smtp4dev"), "60-second Compose readiness wait")
	})
	for _, tc := range []struct{ name, path, source, want string }{
		{"local readiness", "Makefile", makefile + up + " --wait-timeout 60 postgres smtp4dev", ""},
		{"missing", "Makefile", makefile + up + " postgres smtp4dev", "one literal --wait-timeout"},
		{"zero", "Makefile", makefile + up + " --wait-timeout 0", "one literal --wait-timeout"},
		{"over cap", "Makefile", makefile + up + " --wait-timeout 61", "one literal --wait-timeout"},
		{"duplicate", "Makefile", makefile + up + " --wait-timeout=60 --wait-timeout 30", "one literal --wait-timeout"},
		{"variable", "Makefile", makefile + up + " --wait-timeout $(SECONDS)", "one literal --wait-timeout"},
		{"shell variable", "tool.sh", up + " --wait-timeout $SECONDS", "one literal --wait-timeout"},
		{"equals", "tool.sh", up + " --wait-timeout=1 postgres", ""},
		{"docker global flags", "tool.sh", "docker --context local compose up --wait", "unclassified Compose"},
		{"legacy CLI", "tool.sh", "docker-compose up --wait", "unclassified Compose"},
		{"comment", "tool.sh", up + " # --wait-timeout 60", "one literal --wait-timeout"},
		{"comment only", "tool.sh", "# " + up, ""},
		{"other command", "tool.sh", up + " && echo --wait-timeout 60", "one literal --wait-timeout"},
		{"run command", "tool.sh", "docker compose run --rm app worker --wait", ""},
		{"Docker run command", "tool.sh", "docker run --rm worker worker --wait", ""},
		{"Docker exec command", "tool.sh", "/usr/bin/docker exec worker worker --wait", ""},
		{"Docker build argument", "tool.sh", "docker build -f --wait .", ""},
		{"Docker container exec command", "tool.sh", "docker container exec worker worker --wait", ""},
		{"Compose wrapper", "tool.sh", "sudo " + up, "unclassified Compose"},
		{"Compose shell wrapper", "tool.sh", "sh -c '" + up + "'", "unclassified Compose"},
		{"Compose in Docker run", "tool.sh", "docker run --rm worker " + up, "unclassified Compose"},
		{"legacy Compose in Docker exec", "tool.sh", "docker exec worker docker-compose up --wait", "unclassified Compose"},
		{"unknown Docker plugin", "tool.sh", "docker wrapper compose up --wait", "unclassified Compose"},
		{"adjacent Compose wait", "tool.sh", "docker run --rm worker worker --wait && " + up, "one literal --wait-timeout"},
		{"bounded Compose after RUN mount", "tools/dev.Dockerfile", "RUN --mount=type=cache,target=/tmp/cache " + up + " --wait-timeout=60", ""},
		{"unbounded Compose after RUN mount", "tools/dev.Dockerfile", "RUN --mount=type=cache,target=/tmp/cache " + up, "one literal --wait-timeout"},
		{"Docker exec form", "tools/dev.Dockerfile", `RUN ["docker", "compose", "up", "--wait"]`, "unclassified Compose"},
		{"composite run", "tools/action.yml", "runs:\n  using: composite\n  steps:\n    - run: " + up, "one literal --wait-timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deadlineWant(t, deadlineIndexedSource(t, tc.path, tc.source+"\n"), tc.want)
		})
	}
}
