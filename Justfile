# lit build recipes. Building from source links the embedded Dolt engine via
# cgo, which needs ICU/zstd on the toolchain search path. scripts/cgo-env.sh is
# the single source of truth for those paths (a no-op off macOS); every recipe
# that compiles sources it so the flags can never drift between entrypoints.
# [LAW:single-enforcer]

# List available recipes.
default:
    @just --list

# One-time per machine: install the native build deps (macOS) and persist the
# cgo ICU/zstd search paths into `go env`, so plain `go build` / `go test` and
# your IDE all work afterward without sourcing anything. Idempotent.
setup:
    #!/usr/bin/env bash
    set -euo pipefail
    if [ "$(uname -s)" = "Darwin" ]; then
        command -v brew >/dev/null || { echo "Install Homebrew first: https://brew.sh" >&2; exit 1; }
        brew install icu4c@78 zstd
    fi
    source "{{justfile_directory()}}/scripts/cgo-env.sh"
    if [ -n "${CGO_CPPFLAGS:-}" ]; then
        go env -w CGO_CPPFLAGS="$CGO_CPPFLAGS" CGO_LDFLAGS="$CGO_LDFLAGS"
        echo "Persisted ICU/zstd cgo paths into 'go env' — plain go build/test now work."
    else
        echo "No extra cgo flags needed on this platform; go build/test work as-is."
    fi

# Build the lit binary. Stamps internal/version.{Commit,Date,Origin} (not
# Version — see scripts/version-ldflags.sh) so `lit version` reports a real
# commit, build age and provenance rather than "commit unknown, built unknown".
build:
    #!/usr/bin/env bash
    set -euo pipefail
    source "{{justfile_directory()}}/scripts/cgo-env.sh"
    source "{{justfile_directory()}}/scripts/version-ldflags.sh"
    pkg="github.com/promptctl/links-issue-tracker/internal/version"
    go build -buildvcs=false \
        -ldflags "-X ${pkg}.Commit=${LIT_BUILD_COMMIT} -X ${pkg}.Date=${LIT_BUILD_DATE} -X ${pkg}.Origin=${LIT_BUILD_ORIGIN} -X ${pkg}.ReleasedSchema=${LIT_BUILD_RELEASED_SCHEMA} -X ${pkg}.ReleaseHistory=${LIT_BUILD_RELEASE_HISTORY}" \
        ./cmd/lit

# The inner loop: the whole suite minus the generated-scale tests. This is
# what CI's PR gate runs (ci.yml); the skipped tests run nightly in full
# (nightly.yml).
test-short:
    #!/usr/bin/env bash
    set -euo pipefail
    source "{{justfile_directory()}}/scripts/cgo-env.sh"
    go test -short ./...

# Run the test suite — the full lane by default; args pass through, e.g.
# `just test -run TestFoo ./internal/cli/`. The -timeout matches nightly.yml's
# budget because internal/store's real work alone brushes go test's 10-minute
# per-package default; it applies on every path (a later -timeout in args
# wins, since go test takes the last occurrence), so a targeted run against
# the slow package cannot dodge it. [LAW:dataflow-not-control-flow] the
# no-args default is a value, not a second code path.
test *args:
    #!/usr/bin/env bash
    set -euo pipefail
    source "{{justfile_directory()}}/scripts/cgo-env.sh"
    args="{{args}}"
    go test -timeout 30m ${args:-./...}

# Measure what a lit command costs a user: generates lit stores at controlled row
# counts, times every user-facing command against each one, and reports each
# store's bytes on disk. This is the one home of the scale epic's figures — they
# are regenerated, never pasted. `just perf --sizes 0,118` to pick sizes,
# `--sizes design` for the store the size ceiling is derived to hold,
# `--keep <dir>` to leave the generated stores behind for inspection.
perf *args:
    #!/usr/bin/env bash
    set -euo pipefail
    source "{{justfile_directory()}}/scripts/cgo-env.sh"
    # Built and run, not `go run`: go run turns every child failure into its own
    # exit 1, and perfbench's exit status is a contract (2 = the gate failed: a
    # probe over its latency budget, a ceiling input over its allowance, or a
    # storm writer that did not complete, 1 = the run itself failed).
    dir="$(mktemp -d)"
    trap 'rm -rf "$dir"' EXIT
    go build -o "$dir/perfbench" ./tools/perfbench
    "$dir/perfbench" {{args}}

# Lint (depguard lifecycle-boundary rule + style). Needs golangci-lint installed.
lint:
    #!/usr/bin/env bash
    set -euo pipefail
    source "{{justfile_directory()}}/scripts/cgo-env.sh"
    golangci-lint run

# Regenerate internal/lawtokens/canonical_gen.go from the upstream Token index;
# `just lawtokens-sync -check` only reports whether it is out of date. Nightly
# runs the check, since the index lives outside this repository.
lawtokens-sync *args:
    go run ./tools/lawtokens-sync {{args}}

# Build from source and install onto your PATH.
install:
    ./scripts/install.sh
