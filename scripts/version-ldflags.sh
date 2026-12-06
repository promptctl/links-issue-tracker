# shellcheck shell=bash
# version-ldflags.sh — single source of truth for the git commit, build
# timestamp, provenance, released-schema ceiling and release history every
# from-source build stamps into
# internal/version.{Commit,Date,Origin,ReleasedSchema,ReleaseHistory}.
# Source it, then build with:
#
#     source scripts/version-ldflags.sh
#     go build -ldflags "-X ${pkg}.Commit=$LIT_BUILD_COMMIT -X ${pkg}.Date=$LIT_BUILD_DATE -X ${pkg}.Origin=$LIT_BUILD_ORIGIN -X ${pkg}.ReleasedSchema=$LIT_BUILD_RELEASED_SCHEMA -X ${pkg}.ReleaseHistory=$LIT_BUILD_RELEASE_HISTORY" ...
#
# None of the five needs the network: Commit and Date come from local commands
# (git rev-parse --short HEAD, the local system clock), Origin is a literal,
# ReleasedSchema is read from the local release tags by
# `go run ./tools/schema-release-check`, and ReleaseHistory from the same tags
# by `go run ./tools/release-history`, which needs Go and this module's
# dependencies in the local module cache (a from-source build needs both
# anyway). So a from-source build stamps identically on a restricted or
# air-gapped machine. [LAW:one-source-of-truth] the Justfile's `build` recipe
# and scripts/install.sh's source mode both source this, so they cannot drift
# apart. A release build is goreleaser's, which release-validate.yml hands the
# release history it computes the same way.
#
# Deliberately does NOT set Version, and TestOnlyTheJustfileOmitsVersion pins
# that. internal/version.Version == "" is the IsDev discriminator
# (internal/version/version.go): `lit version` reports such a binary as a dev
# build, and `lit upgrade` never calls it already current. Only
# scripts/install.sh's own `git describe`-derived Version deliberately opts a
# checkout out of dev mode; `just build` must not.

# This file is meant to be sourced, not executed: it must export into the
# caller's shell. Executing it would set vars in a child that immediately exits.
if [ "${BASH_SOURCE[0]:-}" = "${0}" ]; then
    echo "version-ldflags.sh is meant to be sourced: 'source scripts/version-ldflags.sh'" >&2
    exit 64
fi

# [LAW:no-silent-failure] a build that cannot resolve HEAD (not a git checkout,
# corrupted repo) stops here with a clear message rather than silently
# stamping an empty commit that `lit version` would render as "unknown" —
# exactly the unstamped state this script exists to eliminate.
LIT_BUILD_COMMIT="$(git rev-parse --short HEAD 2>/dev/null || true)"
if [ -z "$LIT_BUILD_COMMIT" ]; then
    echo "version-ldflags: 'git rev-parse --short HEAD' failed — not a git checkout, or history is unavailable" >&2
    unset LIT_BUILD_COMMIT
    return 1
fi
LIT_BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
# Provenance. Both entrypoints that source this file build from a working tree,
# so both stamp the same value — the discriminator internal/version.FromSource
# reads to decide whether build age means anything. It lives here, beside Commit
# and Date, for the reason they do: one string, two callers, no way to drift.
# [LAW:one-source-of-truth]
LIT_BUILD_ORIGIN="source"
# The released-schema ceiling: the highest migration in the newest local
# release tag's registry, read by tools/schema-release-check, the same reading
# install.sh's guard makes. A lit built from a tree ahead of every release
# carries the release's ceiling, so it migrates no existing workspace past it
# and pushes no commit above it. With no local release tag the ceiling is 0.
# A stale tag list can only lower it, which fails closed.
# The tags and the checker are this repository's, wherever the caller's cwd is.
_lit_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/release-tags.sh
. "$_lit_root/scripts/release-tags.sh"
# Only this checkout's own tags count: a tree with no .git of its own (a source
# tarball, even one unpacked inside another repo) has none, and stamps 0@none,
# as install.sh's guard reads it.
# The tags are listed once, and a listing that fails stops the build: its
# empty output would read as "no release", which stamps ceiling 0 and no
# release history, a build that passes for a normal one. [LAW:no-silent-failure]
_lit_tags=""
if [ -e "$_lit_root/.git" ]; then
    if ! _lit_all_tags="$(git -C "$_lit_root" tag --list)"; then
        echo "version-ldflags: could not list this checkout's tags" >&2
        unset _lit_root _lit_all_tags
        return 1
    fi
    _lit_tags="$(printf '%s\n' "$_lit_all_tags" | release_tags)"
    unset _lit_all_tags
fi
_lit_newest_tag="$(printf '%s\n' "$_lit_tags" | tail -1)"
if ! _lit_released="$(cd "$_lit_root" && GOFLAGS="${GOFLAGS:+$GOFLAGS }-buildvcs=false" go run ./tools/schema-release-check -released-schema "$_lit_newest_tag")"; then
    echo "version-ldflags: could not read the released schema of tag '${_lit_newest_tag}'" >&2
    unset _lit_root _lit_newest_tag _lit_released
    return 1
fi
# <version>@<tag it was read from>, or @none with no release tag, so `lit
# version` and a refusal can say where the ceiling came from.
LIT_BUILD_RELEASED_SCHEMA="${_lit_released}@${_lit_newest_tag:-none}"
# The release history: every local release tag's version, day and forward
# schema (tools/release-history), which a contract's minimum wait is counted
# on. With no release tag it is empty, and no contract's wait has passed.
if ! LIT_BUILD_RELEASE_HISTORY="$(cd "$_lit_root" && printf '%s\n' "$_lit_tags" | GOFLAGS="${GOFLAGS:+$GOFLAGS }-buildvcs=false" go run ./tools/release-history)"; then
    echo "version-ldflags: could not read the release history of this checkout's tags" >&2
    unset _lit_root _lit_tags _lit_newest_tag _lit_released LIT_BUILD_RELEASE_HISTORY
    return 1
fi
unset _lit_root _lit_tags _lit_newest_tag _lit_released
export LIT_BUILD_COMMIT LIT_BUILD_DATE LIT_BUILD_ORIGIN LIT_BUILD_RELEASED_SCHEMA LIT_BUILD_RELEASE_HISTORY
