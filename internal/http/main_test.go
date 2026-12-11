package http_test

import (
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/softsrv/chorus/internal/testnet"
)

// finishChecks run once after every test in the package passed; each returns
// the problems it found. The integration build registers the route contract
// check here (router_contract_coverage_integration_test.go).
var finishChecks []func() []string

// childProblemEnv makes a child run of this binary register one failing
// finish check, so TestMainFinishExitCodes can watch TestMain's exit path.
const childProblemEnv = "CHORUS_HTTP_TEST_FINISH_PROBLEM"

func TestMain(m *testing.M) {
	restore := testnet.RefuseExternal()
	code := m.Run()
	restore()
	if os.Getenv(childProblemEnv) != "" {
		finishChecks = append(finishChecks, func() []string { return []string{"planted finish problem"} })
	}
	os.Exit(finish(code, finishChecks, os.Stderr))
}

// finish runs every check when the tests passed, writes each problem to out
// and turns a passing code into 1 if any check found one; a failing code is
// returned as it is, its checks not run (a failed run's coverage means
// nothing).
func finish(code int, checks []func() []string, out io.Writer) int {
	if code != 0 {
		return code
	}
	failed := false
	for _, check := range checks {
		for _, problem := range check() {
			failed = true
			if _, err := fmt.Fprintln(out, "route contract:", problem); err != nil {
				return 1 // the problem could not even be told: the run still fails
			}
		}
	}
	if failed {
		return 1
	}
	return 0
}
