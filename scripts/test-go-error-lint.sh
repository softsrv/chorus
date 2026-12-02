#!/usr/bin/env bash
# Exercise the same Go lint target and config as CI in a disposable Go module.
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT
cp "$root/"{Makefile,.golangci.yml,go.mod,go.sum} "$fixture/"
mkdir -p "$fixture/internal/archtest"
cp "$root/internal/archtest/"{assertions,boundaries}_test.go "$fixture/internal/archtest/"
cd -- "$fixture"
export GOWORK=off
go mod edit -module=example.invalid/lintfixture

cat >fixture.go <<'EOF'
package fixture

import (
    "io"

    id "github.com/google/uuid"
)

func CheckedUUID() (id.UUID, error) { return id.NewV7() }

func TimingOnly(c io.Closer) {
	_ = c.Close() //nolint:errcheck // Fixture positive control: this directive is specific, explained, and needed.
}
EOF
make lint

cat >fixture.go <<'EOF'
package fixture

import "io"

func Standalone(w io.Writer) {
	w.Write(nil)
}

func Deferred(c io.Closer) {
	defer c.Close()
}

func Blank(r io.Reader) {
	_, _ = r.Read(nil)
}

func SingleAssertion(v any) string {
	return v.(string)
}

func BlankAssertion(v any) string {
	n, _ := v.(string)
	return n
}

func Bare(c io.Closer) {
	_ = c.Close() //nolint
}

func Unexplained(c io.Closer) {
	_ = c.Close() //nolint:errcheck
}

func Stale(c io.Closer) error {
	return c.Close() //nolint:errcheck // The result is no longer discarded.
}
EOF
if output=$(make lint 2>&1); then
    printf 'expected the broken lint fixture to fail\n%s\n' "$output" >&2
    exit 1
fi

# Assert each analyzer and source line: a compiler or infrastructure error
# must not count as detecting the deliberately discarded results.
expect() {
    local line=$1 linter=$2
    if ! grep -Eq "^fixture\.go:${line}:[0-9]+: .* \(${linter}\)$" <<<"$output"; then
        printf 'missing %s diagnostic at fixture.go:%s\n%s\n' "$linter" "$line" "$output" >&2
        exit 1
    fi
}
for line in 6 10 14 18 22; do
    expect "$line" errcheck
done
for line in 27 31 35; do
    expect "$line" nolintlint
done
printf 'Go error lint fixtures: 1 accepted exception, 8 expected diagnostics\n'

# An exception in the bootstrap file does not allow a second exit in that file.
# All negative inputs are valid Go and checked by the same pinned analyzer.
mkdir -p cmd/app
rm fixture.go
cat >cmd/app/main.go <<'EOF'
package main

import (
    "os"
    logger "log"

    id "github.com/google/uuid"
)

func main() { startup(); UnreviewedExit(); UnreviewedPanic(); _, _, _, _ = MakeID, Must, LogFatal, LogPanic; PanicViaLogger(logger.Default()) }
func startup() {
    os.Exit(1) //nolint:forbidigo // Fixture control: the process cannot start.
}
func UnreviewedExit() { os.Exit(1) }
func UnreviewedPanic() { panic("bad input") }
var MakeID = id.MustParse
var Must = id.Must
var LogFatal = logger.Fatal
var LogPanic = logger.Panicf
func PanicViaLogger(l *logger.Logger) { l.Panicln("bad input") }
EOF

if output=$(make lint 2>&1); then
    printf 'expected crash primitives to fail lint\n%s\n' "$output" >&2
    exit 1
fi
for line in {14..20}; do
    if ! grep -Eq "^cmd/app/main\.go:${line}:[0-9]+: .* \(forbidigo\)$" <<<"$output"; then
        printf 'missing forbidigo diagnostic at cmd/app/main.go:%s\n%s\n' "$line" "$output" >&2
        exit 1
    fi
done
if grep -Eq '^cmd/app/main\.go:12:' <<<"$output"; then
    printf 'the explained startup exception was not accepted\n%s\n' "$output" >&2
    exit 1
fi
printf 'Go crash lint fixtures: 7 expected diagnostics, 1 accepted startup exception\n'

# The outer comma-ok hides the inner assertion from errcheck. The architecture
# check still has to run from make lint and name the physical source location.
rm cmd/app/main.go
cat >fixture.go <<'EOF'
package fixture

func Bad(v any) bool {
    _, ok := v.(interface{ String() string }).(interface{ Run() })
    return ok
}
EOF
if output=$(make lint 2>&1); then
    printf 'expected the nested single-value assertion to fail lint\n%s\n' "$output" >&2
    exit 1
fi
if ! grep -Eq 'fixture\.go:4:[0-9]+: use a comma-ok type assertion' <<<"$output"; then
    printf 'missing assertion guard diagnostic at fixture.go:4\n%s\n' "$output" >&2
    exit 1
fi
printf 'Go assertion lint fixture: 1 expected architecture diagnostic\n'

# A logging control runs independently so it must actually pass the same gate.
cat >fixture.go <<'EOF'
package fixture

import (
    "context"
    "fmt"
    "io"
    "log/slog"
)

func Structured(ctx context.Context, w io.Writer) (int, error) {
    slog.LogAttrs(ctx, slog.LevelInfo, "fixture event", slog.Int("item_count", 2))
    return fmt.Fprintf(w, "%s", fmt.Sprintf("%d", 2))
}
EOF
make lint

cat >fixture.go <<'EOF'
package fixture

import (
    "context"
    console "fmt"
    logger "log"
    "log/slog"
)

func Raw(l *logger.Logger) (int, error) {
    print("raw")
    println("raw")
    logger.Println("raw")
    l.Printf("raw %d", 2)
    return console.Println("raw")
}

func Unstructured(ctx context.Context, msg string) {
    slog.Info("context missing")
    slog.LogAttrs(ctx, slog.LevelInfo, msg)
    slog.InfoContext(ctx, "positional", "item_count", 2)
    slog.LogAttrs(ctx, slog.LevelInfo, "bad key", slog.Int("itemCount", 2))
}
EOF
if output=$(make lint 2>&1); then
    printf 'expected nonconforming Go logging to fail lint\n%s\n' "$output" >&2
    exit 1
fi
for line in {11..15}; do
    expect "$line" forbidigo
done
for line in {19..22}; do
    expect "$line" sloglint
done
printf 'Go logging lint fixtures: 1 accepted control, 9 expected diagnostics\n'
