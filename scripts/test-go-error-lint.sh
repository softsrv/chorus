#!/usr/bin/env bash
# Exercise the same pinned lint target and config as CI in a disposable Go module.
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT
cp "$root/Makefile" "$root/.golangci.yml" "$fixture/"
cd -- "$fixture"
export GOWORK=off
go mod init example.invalid/lintfixture

cat >fixture.go <<'EOF'
package fixture

import "io"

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
