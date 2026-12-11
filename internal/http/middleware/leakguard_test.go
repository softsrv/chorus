package middleware_test

import (
	"slices"
	"strings"
	"testing"
	"time"
)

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
