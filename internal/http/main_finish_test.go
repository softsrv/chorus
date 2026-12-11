package http_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestFinish(t *testing.T) {
	problem := func() []string { return []string{"a", "b"} }
	clean := func() []string { return nil }
	ran := false
	spy := func() []string { ran = true; return nil }

	var out bytes.Buffer
	if got := finish(0, []func() []string{clean, problem}, &out); got != 1 {
		t.Errorf("passing run with problems: code %d, want 1", got)
	}
	if !strings.Contains(out.String(), "route contract: a\n") || !strings.Contains(out.String(), "route contract: b\n") {
		t.Errorf("output %q, want both problems", out.String())
	}

	out.Reset()
	if got := finish(0, []func() []string{clean}, &out); got != 0 || out.Len() != 0 {
		t.Errorf("clean run: code %d output %q, want 0 and nothing", got, out.String())
	}
	if got := finish(0, nil, &out); got != 0 {
		t.Errorf("no checks: code %d, want 0", got)
	}
	if got := finish(3, []func() []string{spy}, &out); got != 3 || ran {
		t.Errorf("failed run: code %d ran=%v, want 3 and the check not run", got, ran)
	}
}

// TestMainFinishExitCodes runs this test binary as a child, so TestMain's
// own exit path is exercised: a passing run exits 0, and a passing run whose
// finish check finds a problem exits 1 and prints it.
func TestMainFinishExitCodes(t *testing.T) {
	if os.Getenv(childProblemEnv) != "" {
		return // the child's own run of this test
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	run := func(env ...string) (int, string) {
		cmd := exec.Command(exe, "-test.run=^TestFinish$", "-test.count=1")
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return 0, string(out)
		case errors.As(err, &exit):
			return exit.ExitCode(), string(out)
		default:
			t.Fatalf("run child: %v", err)
			return -1, ""
		}
	}
	if code, out := run(); code != 0 {
		t.Errorf("clean child: exit %d, want 0\n%s", code, out)
	}
	code, out := run(childProblemEnv + "=1")
	if code != 1 || !strings.Contains(out, "route contract: planted finish problem") {
		t.Errorf("child with a finish problem: exit %d, want 1 and the problem printed\n%s", code, out)
	}
}
