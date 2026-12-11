package middleware_test

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Goroutine-leak guard for this package's tests: after the tests pass, any
// goroutine still alive (e.g. a rate-limiter sweeper whose context was never
// cancelled) fails the package run and its stacks are printed.

const (
	leakWaitTimeout  = 2 * time.Second
	leakPollInterval = 25 * time.Millisecond
)

// allowedFrames are frames of goroutines that tests or the Go toolchain may
// legitimately leave behind; a goroutine whose stack holds one is not a leak.
var allowedFrames = []string{
	"os/signal.signal_recv", // os/signal's receiver, started once by any signal.Notify
	"os/signal.loop",
	"testing.(*M)",     // the test main's own helpers
	"testing.(*T).Run", // the running test runner
	"testing.runTests",
}

func TestMain(m *testing.M) {
	code := m.Run()
	var leaked []string
	if code == 0 {
		leaked = waitForNoLeaks(currentGoroutines, leakWaitTimeout, leakPollInterval)
	}
	code = exitCode(code, leaked)
	if code != 0 && len(leaked) > 0 {
		fmt.Fprintf(os.Stderr, "goroutine leak: %d goroutine(s) still running after the tests:\n\n%s\n",
			len(leaked), strings.Join(leaked, "\n\n"))
	}
	os.Exit(code)
}

// currentGoroutines returns a dump of every goroutine's stack, the caller's first.
func currentGoroutines() string {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return string(buf[:n])
		}
		buf = make([]byte, 2*len(buf))
	}
}

// leakedGoroutines returns the stack of each goroutine in a runtime.Stack dump
// other than the first (the caller) and those holding an allowlisted frame.
func leakedGoroutines(dump string) []string {
	var leaked []string
	for i, block := range strings.Split(strings.TrimSpace(dump), "\n\n") {
		block = strings.TrimSpace(block)
		if i == 0 || block == "" || hasAllowedFrame(block) {
			continue
		}
		leaked = append(leaked, block)
	}
	return leaked
}

func hasAllowedFrame(block string) bool {
	for _, f := range allowedFrames {
		if strings.Contains(block, f) {
			return true
		}
	}
	return false
}

// waitForNoLeaks polls snapshot every interval until it reports no leaked
// goroutines or timeout passes, and returns the goroutines still leaked.
func waitForNoLeaks(snapshot func() string, timeout, interval time.Duration) []string {
	deadline := time.Now().Add(timeout)
	for {
		leaked := leakedGoroutines(snapshot())
		if len(leaked) == 0 || !time.Now().Before(deadline) {
			return leaked
		}
		time.Sleep(interval)
	}
}

// exitCode keeps the tests' own code when they failed (the leak check is
// skipped) and otherwise fails with 1 when goroutines leaked.
func exitCode(testsCode int, leaked []string) int {
	if testsCode != 0 {
		return testsCode
	}
	if len(leaked) > 0 {
		return 1
	}
	return 0
}
