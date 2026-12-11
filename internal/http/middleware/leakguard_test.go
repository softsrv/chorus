package middleware_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/softsrv/chorus/internal/http/middleware"
)

// leakGuardChildEnv selects a child mode of TestLeakGuardChild. It is set only
// by TestLeakGuardExit on the child test binary it starts, so in a normal
// `go test` run the child modes never trigger.
const leakGuardChildEnv = "CHORUS_LEAKGUARD_CHILD"

// TestLeakGuardChild is run only as a child of TestLeakGuardExit: "leak" passes
// but leaves a real rate-limiter sweeper running; "fail" leaves one and fails.
func TestLeakGuardChild(t *testing.T) {
	mode := os.Getenv(leakGuardChildEnv)
	if mode == "" {
		t.Skip("child mode of TestLeakGuardExit; runs only in the child binary it starts")
	}
	// Deliberately never cancelled: the sweeper outlives the test.
	_ = middleware.NewRateLimiter(context.Background(), 1, time.Minute, middleware.IPKeyFunc(0))
	switch mode {
	case "leak":
	case "fail":
		t.Fatal("deliberate failure for TestLeakGuardExit")
	default:
		t.Fatalf("unknown %s mode %q", leakGuardChildEnv, mode)
	}
}

// TestLeakGuardExit runs this package's own test binary, through the real
// TestMain, in each child mode and checks its exit status and report.
func TestLeakGuardExit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mode           string
		wantExit       int
		wantStderr     []string
		wantStdout     []string
		forbidInStderr []string
	}{
		{
			mode:     "leak",
			wantExit: 1,
			wantStderr: []string{
				"goroutine leak: 1 goroutine(s) still running after the tests:",
				"middleware.(*RateLimiter).sweep",
			},
		},
		{
			mode:           "fail",
			wantExit:       1,
			wantStdout:     []string{"--- FAIL: TestLeakGuardChild", "deliberate failure for TestLeakGuardExit"},
			forbidInStderr: []string{"goroutine leak"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLeakGuardChild$", "-test.count=1")
			cmd.Env = append(os.Environ(), leakGuardChildEnv+"="+tc.mode)
			cmd.WaitDelay = 5 * time.Second
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if ctx.Err() != nil {
				t.Fatalf("child %q did not finish in time: %v\nstdout:\n%s\nstderr:\n%s", tc.mode, ctx.Err(), &stdout, &stderr)
			}
			var exitErr *exec.ExitError
			code := 0
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			} else if err != nil {
				t.Fatalf("running child %q: %v", tc.mode, err)
			}
			if code != tc.wantExit {
				t.Errorf("child %q exit = %d, want %d", tc.mode, code, tc.wantExit)
			}
			for _, s := range tc.wantStderr {
				if !strings.Contains(stderr.String(), s) {
					t.Errorf("child %q stderr lacks %q", tc.mode, s)
				}
			}
			for _, s := range tc.wantStdout {
				if !strings.Contains(stdout.String(), s) {
					t.Errorf("child %q stdout lacks %q", tc.mode, s)
				}
			}
			for _, s := range tc.forbidInStderr {
				if strings.Contains(stderr.String(), s) {
					t.Errorf("child %q stderr holds %q", tc.mode, s)
				}
			}
			if t.Failed() {
				t.Logf("stdout:\n%s\nstderr:\n%s", &stdout, &stderr)
			}
		})
	}
}

const (
	callerBlock = "goroutine 1 [running]:\nmain.main()\n\t/x/main.go:10 +0x1d"
	sweepBlock  = "goroutine 7 [select]:\ngithub.com/softsrv/chorus/internal/http/middleware.(*RateLimiter).sweep(0xc000010000, {0x1, 0x2})\n\t/x/ratelimit.go:148 +0x9c\ncreated by github.com/softsrv/chorus/internal/http/middleware.NewRateLimiter in goroutine 1\n\t/x/ratelimit.go:43 +0x1f"
	signalBlock = "goroutine 5 [syscall]:\nos/signal.signal_recv()\n\t/go/signal_unix.go:28 +0x13"
	otherBlock  = "goroutine 9 [chan receive]:\nexample.com/pkg.worker()\n\t/x/w.go:1 +0x1"
)

func dump(blocks ...string) string { return strings.Join(blocks, "\n\n") + "\n" }

func TestLeakedGoroutines(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		dump string
		want []string
	}{
		{"only the caller", dump(callerBlock), nil},
		{"caller and allowlisted signal receiver", dump(callerBlock, signalBlock), nil},
		{"sweeper is leaked", dump(callerBlock, sweepBlock), []string{sweepBlock}},
		{"unknown goroutine is leaked", dump(callerBlock, otherBlock), []string{otherBlock}},
		{"leaks amid allowlisted ones", dump(callerBlock, signalBlock, sweepBlock, otherBlock), []string{sweepBlock, otherBlock}},
		{"first block is the caller even if it looks like a sweeper", dump(sweepBlock), nil},
		{"empty dump", "", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := leakedGoroutines(tc.dump); !slices.Equal(got, tc.want) {
				t.Fatalf("leakedGoroutines = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWaitForNoLeaks(t *testing.T) {
	t.Parallel()
	t.Run("goroutine exiting within the window is not reported", func(t *testing.T) {
		t.Parallel()
		calls := 0
		snapshot := func() string {
			calls++
			if calls < 3 {
				return dump(callerBlock, sweepBlock)
			}
			return dump(callerBlock)
		}
		if got := waitForNoLeaks(snapshot, time.Second, time.Millisecond); len(got) != 0 {
			t.Fatalf("leaked = %q, want none", got)
		}
		if calls != 3 {
			t.Fatalf("snapshot calls = %d, want 3", calls)
		}
	})
	t.Run("goroutine alive at the deadline is reported", func(t *testing.T) {
		t.Parallel()
		snapshot := func() string { return dump(callerBlock, sweepBlock) }
		start := time.Now()
		got := waitForNoLeaks(snapshot, 20*time.Millisecond, time.Millisecond)
		if !slices.Equal(got, []string{sweepBlock}) {
			t.Fatalf("leaked = %q, want the sweeper", got)
		}
		if time.Since(start) < 20*time.Millisecond {
			t.Fatalf("returned before the deadline: %v", time.Since(start))
		}
	})
}

func TestExitCode(t *testing.T) {
	t.Parallel()
	leak := []string{sweepBlock}
	tests := []struct {
		name   string
		tests  int
		leaked []string
		want   int
	}{
		{"clean run", 0, nil, 0},
		{"passed with a leak", 0, leak, 1},
		{"failed keeps its code and skips the leak check", 2, leak, 2},
		{"failed without leak", 1, nil, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := exitCode(tc.tests, tc.leaked); got != tc.want {
				t.Fatalf("exitCode(%d, %q) = %d, want %d", tc.tests, tc.leaked, got, tc.want)
			}
		})
	}
}
