#!/usr/bin/env bash
#
# [LAW:single-enforcer] One installer, one target-resolution rule, one stale
# detector. The "what to install" varies; "where + safety checks" do not.
# [LAW:one-source-of-truth] Source builds inject version/commit/date/origin via
# ldflags so `lit version` reports something meaningful even for ad-hoc
# checkouts; release-download mode trusts the prebuilt binary's already-baked
# stamps (set by goreleaser).
set -euo pipefail

# The help --help prints, and this script's description. A heredoc, not this
# file's header read back through $0: piped from curl the script is no file.
usage() {
    cat <<'EOF'
install.sh — install `lit` from one of three sources:

  (default)              build from this checkout's source (go build, ldflag-stamped)
  --from-release <tag>   download the published release archive for that tag
  --latest-release       download the latest published release archive; the
                         GitHub API lookup authenticates with GH_TOKEN or
                         GITHUB_TOKEN when either is set

All modes write to the same target directory (the dir on $PATH that already
owns a `lit` if any; otherwise $GOBIN) and run the same stale-binary
detector. Switching modes is a single flag, not a different script.

The source build refuses a tree carrying a migration the newest local
vX.Y.Z tag does not (exit 3), and a checkout with no such tag (exit 1);
install a release instead. A tree no release supports is for go test and
scratch workspaces only (CONTRIBUTING.md).
EOF
}
USAGE_LINE="usage: install.sh [--from-release <tag>|--latest-release]"

# [LAW:one-source-of-truth] exception: release.DefaultBaseURL and
# release.DefaultLatestReleaseURL, copied because release-download mode runs
# piped from curl with no checkout to read them from.
# TestInstallFetchesTheReleaseURLsLitUpgradeFetches fails when lit upgrade and
# this script request different URLs.
REPO_DOWNLOAD_BASE="https://github.com/promptctl/links-issue-tracker/releases/download"
REPO_LATEST_API="https://api.github.com/repos/promptctl/links-issue-tracker/releases/latest"
# Where a release-mode refusal points: release mode usually runs piped from
# curl, with no checkout whose scripts/install.sh a bare path could name.
SOURCE_BUILD_HINT="build from source instead: clone https://github.com/promptctl/links-issue-tracker and run bash <checkout>/scripts/install.sh"

# This machine's platform as Go names it — what runtime.GOOS and runtime.GOARCH
# report to a lit binary, and so what release.CurrentPlatform selects from a
# release manifest. Windows shells (Git Bash/MSYS, Cygwin) report their own
# kernel names; the Go platform is windows.
goos="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$goos" in mingw*|msys*|cygwin*) goos="windows" ;; esac
goarch="$(uname -m)"
case "$goarch" in x86_64) goarch="amd64" ;; aarch64) goarch="arm64" ;; i?86) goarch="386" ;; armv*) goarch="arm" ;; esac

# [LAW:one-source-of-truth] One variable names the on-disk binary across every
# mode: from-release extraction validation, the version check on the staged
# binary, the atomic rename, and the stale-binary scan that walks PATH. On windows the
# executable is `lit.exe` (goreleaser appends .exe for windows archives; Go
# does the same when compiling for GOOS=windows).
case "$goos" in
    windows) BIN_NAME="lit.exe" ;;
    *) BIN_NAME="lit" ;;
esac

# realpath_compat — resolve a symlink chain to its canonical absolute path.
#
# [LAW:single-enforcer] One resolver used by both the target-dir lookup and
# the stale-binary detector.
#
# Tool cascade, in order of preference:
#   1. `realpath`     — modern coreutils (Linux) and BSD utils (macOS 10.11+)
#   2. `readlink -f`  — GNU coreutils; BSD readlink (older macOS) lacks -f
#   3. pure-shell     — walks the link chain manually, works anywhere POSIX
#
# Release-download mode is explicitly Go-free, and this script must not require
# python3 either; the pure-shell branch is the genuine last-resort that needs
# no external tools at all.
realpath_compat() {
    local path="$1"
    if command -v realpath >/dev/null 2>&1; then
        realpath "$path"
        return
    fi
    if readlink -f / >/dev/null 2>&1; then
        readlink -f "$path"
        return
    fi
    # Pure-shell branch (no preferred-resolver dependency): if bare `readlink`
    # exists, walk the symlink chain with it; either way, canonicalize the
    # final directory portion via `cd ... && pwd -P`. `readlink` (without
    # flags) is NOT POSIX — it's a BSD/GNU/busybox extension — so when it's
    # absent we degrade by skipping the symlink walk and canonicalizing the
    # input path directly. Non-symlinked paths get the correct answer either
    # way; symlinked paths on a system without any of `realpath`, GNU
    # `readlink -f`, or bare `readlink` return as-given, which is the best
    # we can do with only POSIX tools (`cd`, `pwd -P`, `dirname`, `basename`).
    # Arithmetic loop, not `seq` — `seq` is not POSIX.
    # Cap depth at 40, matching POSIX SYMLOOP_MAX.
    local target="$path" i=0 link dir
    if command -v readlink >/dev/null 2>&1; then
        while [ "$i" -lt 40 ]; do
            [ -L "$target" ] || break
            link="$(readlink "$target")"
            case "$link" in
                /*) target="$link" ;;
                *)  target="$(dirname "$target")/$link" ;;
            esac
            i=$((i + 1))
        done
    fi
    dir="$(cd "$(dirname "$target")" 2>/dev/null && pwd -P || true)"
    if [ -n "$dir" ]; then
        echo "$dir/$(basename "$target")"
    else
        echo "$path"
    fi
}

mode="source"
release_tag=""
# `mode_flag_seen` tracks whether a mode-selecting flag has been passed.
# `--from-release` and `--latest-release` are mutually exclusive — accepting
# both silently (last-wins) means an accidental extra flag changes the
# install source without warning. [LAW:no-mode-explosion] one mode per
# invocation; conflicts are a usage error, not last-wins.
mode_flag_seen=""
while [ $# -gt 0 ]; do
    case "$1" in
        --from-release)
            if [ -n "$mode_flag_seen" ]; then
                echo "error: cannot combine $mode_flag_seen with --from-release" >&2
                echo "$USAGE_LINE" >&2
                exit 2
            fi
            mode_flag_seen="--from-release"
            mode="release"
            release_tag="${2:-}"
            if [ -z "$release_tag" ]; then
                echo "error: --from-release requires a tag (e.g. v0.1.0)" >&2
                exit 2
            fi
            shift 2
            ;;
        --latest-release)
            if [ -n "$mode_flag_seen" ]; then
                echo "error: cannot combine $mode_flag_seen with --latest-release" >&2
                echo "$USAGE_LINE" >&2
                exit 2
            fi
            mode_flag_seen="--latest-release"
            mode="latest"
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "error: unknown flag: $1" >&2
            echo "$USAGE_LINE" >&2
            exit 2
            ;;
    esac
done

# --- the checkout a source build reads ---------------------------------------
#
# The source build builds the lit checkout this script sits in, from its root.
# Read from stdin, as curl | bash runs it, the script sits in no file, and "/"
# stands in for its directory; a copy outside a checkout (a download, or
# bash <(curl ...)) sits beside no lit source. Both are refused here, before
# anything touches the filesystem. The release modes read nothing from a
# checkout and run where they were invoked. [LAW:no-silent-failure]
LIT_MODULE="github.com/promptctl/links-issue-tracker"
if [ "$mode" = source ]; then
    ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]:-/}")/.." && pwd)"
    if ! grep -sqx "module $LIT_MODULE" "$ROOT_DIR/go.mod"; then
        echo "error: the source build builds the lit checkout holding this script, and this script is in none; run bash <checkout>/scripts/install.sh, or install a release with --from-release <tag> or --latest-release" >&2
        exit 1
    fi
    cd "$ROOT_DIR"
fi

# --- target-dir resolution: identical across all modes -----------------------
#
# Priority: existing-lit-on-PATH > $GOBIN env > `go env GOBIN/GOPATH` (if Go
# is installed) > $HOME/.local/bin (universal fallback). Release-download
# modes do NOT require Go, so the go-env path must degrade gracefully.

TARGET_DIR=""
# `type -P` returns ONLY a filesystem path — empty string for shell
# functions, aliases, and builtins. `command -v` would return the name
# itself in those cases, which `realpath_compat`/`dirname` would treat
# as relative to CWD and silently install into the repo. [LAW:types-are-the-program]
# the value flowing into TARGET_DIR has to be a real executable path or
# unset; we narrow the predicate so the wrong shape can't reach the body.
EXISTING="$(type -P lit 2>/dev/null || true)"
if [ -n "$EXISTING" ] && [ -x "$EXISTING" ]; then
    # Resolve symlinks so we update the real file, not a dangling link.
    REAL_EXISTING="$(realpath_compat "$EXISTING")"
    TARGET_DIR="$(dirname "$REAL_EXISTING")"
fi

if [ -z "$TARGET_DIR" ]; then
    TARGET_DIR="${GOBIN:-}"
fi

# GOBIN and GOPATH are the user's settings, read from "/": inside a module, the
# module's go line can switch the go command to another toolchain, or fail it.
if [ -z "$TARGET_DIR" ] && command -v go >/dev/null 2>&1; then
    TARGET_DIR="$(cd / && go env GOBIN 2>/dev/null || true)"
    if [ -z "$TARGET_DIR" ]; then
        GOPATH_BIN="$(cd / && go env GOPATH 2>/dev/null | cut -d: -f1)"
        if [ -n "$GOPATH_BIN" ]; then
            TARGET_DIR="$GOPATH_BIN/bin"
        fi
    fi
fi

# Universal fallback. Works without Go installed. `${TARGET_DIR:-$HOME/...}`
# only escape-hatches an unset TARGET_DIR; $HOME inside the default body is
# evaluated under normal substitution rules, so an unset HOME (minimal /
# non-login environments) would trip `set -u` with an unhelpful unbound-
# variable error. Probe HOME explicitly and emit a targeted message instead.
if [ -z "$TARGET_DIR" ]; then
    if [ -z "${HOME:-}" ]; then
        echo "error: cannot determine install directory — \$HOME is unset and no other source identified one" >&2
        echo "       options: set GOBIN, or install Go (so GOPATH resolves), or run with HOME defined" >&2
        exit 1
    fi
    TARGET_DIR="$HOME/.local/bin"
fi
mkdir -p "$TARGET_DIR"

# Every mode stages its binary at "$tmp/$BIN_NAME"; the one rename after the
# mode dispatch installs it. The staging dir is on the SAME filesystem as
# TARGET_DIR, so that rename is atomic (cross-FS mv is a copy+unlink): a
# process already running the old lit keeps its inode, and nothing ever execs
# a half-written file. Writing the build straight to "$TARGET_DIR/$BIN_NAME"
# rewrites the file other sessions on this machine are running.
# [LAW:single-enforcer] one install step; the modes differ only in what they stage.
tmp="$(mktemp -d "$TARGET_DIR/.lit-install.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

# --- mode dispatch -----------------------------------------------------------

case "$mode" in
    source)
        # Refuse a tree whose schema no release supports, before lit is built:
        # an installed lit runs inside real workspaces, and a migration no
        # release carries would move a workspace's schema past every release.
        # The newest local release tag is the comparison's "released". A tag
        # missing from the local list only makes it refuse a tree it could
        # pass; every local vX.Y.Z tag is trusted as published, and only the
        # release pipeline makes one. The tags are this checkout's own: a tree
        # with no .git of its own (a source tarball, even one unpacked inside
        # another repo) has none, and is refused. The checker prints the
        # comparison on every run and exits 3 when the tree carries a migration
        # the release does not, 1 when the tree cannot be shown released. It
        # is built, not `go run`, because `go run` reports every failure as 1.
        # [LAW:single-enforcer]
        # shellcheck source=scripts/release-tags.sh
        . "$ROOT_DIR/scripts/release-tags.sh"
        tags=""
        if [ -e "$ROOT_DIR/.git" ]; then
            tags="$(git tag --list)"
        fi
        newest_tag="$(printf '%s\n' "$tags" | newest_release_tag)"
        checker="$tmp/schema-release-check${BIN_NAME#lit}"
        GOFLAGS="${GOFLAGS:+$GOFLAGS }-buildvcs=false" go build -o "$checker" ./tools/schema-release-check
        "$checker" "$newest_tag"
        # ldflag-stamp the build so `lit version` reports meaningful identity
        # for source builds (releases stamp via goreleaser; this is the
        # equivalent for ad-hoc checkouts). The guard above has already
        # refused a tree with no git metadata, so describe always has a
        # commit to name.
        ver="$(git describe --tags --always --dirty)"
        # Strip a leading `v` so the source-build Version matches goreleaser's
        # convention. goreleaser's `.Version` template emits `0.1.0` for tag
        # `v0.1.0`; downstream consumers (the manifest, archive filenames,
        # `lit version`) all speak that v-stripped dialect. `git describe`
        # emits `v0.1.0` (or `v0.1.0-5-gabcdefg-dirty`), so without this
        # normalization a source build of the same commit would report
        # `lit v0.1.0` while a release build reports `lit 0.1.0`.
        # [LAW:one-source-of-truth] one canonical format for Version across
        # both producers; the source-build adapter aligns to the release form.
        # Bare SHAs from `git describe --always` are hex and never start
        # with `v`.
        ver="${ver#v}"
        pkg="$LIT_MODULE/internal/version"
        # Put ICU/zstd on the cgo search path for the embedded Dolt engine. This
        # is the single source of truth for those flags (a no-op off macOS), so
        # the source build here and the Justfile recipes never drift apart.
        # [LAW:one-source-of-truth] Sourced only in source mode — the
        # release/latest download modes build nothing and must not require ICU.
        # shellcheck source=scripts/cgo-env.sh
        . "$ROOT_DIR/scripts/cgo-env.sh"
        # Commit + Date come from the same source `just build` uses, so the two
        # from-source entrypoints can never stamp different values for the same
        # checkout. [LAW:one-source-of-truth]
        # shellcheck source=scripts/version-ldflags.sh
        . "$ROOT_DIR/scripts/version-ldflags.sh"
        # Origin comes from version-ldflags.sh too, and it is what keeps this
        # mode honest: the `git describe` Version above makes IsDev false, so
        # without a stamped provenance a binary installed from a working tree
        # would present itself as a release and its build age would stop being
        # reported at all. [LAW:one-source-of-truth]
        GOFLAGS="${GOFLAGS:+$GOFLAGS }-buildvcs=false" go build \
            -ldflags "-X ${pkg}.Version=${ver} -X ${pkg}.Commit=${LIT_BUILD_COMMIT} -X ${pkg}.Date=${LIT_BUILD_DATE} -X ${pkg}.Origin=${LIT_BUILD_ORIGIN} -X ${pkg}.ReleasedSchema=${LIT_BUILD_RELEASED_SCHEMA} -X ${pkg}.ReleaseHistory=${LIT_BUILD_RELEASE_HISTORY}" \
            -o "$tmp/$BIN_NAME" ./cmd/lit
        ;;
    release|latest)
        # curl is the single transport for release-download mode. Probe it
        # explicitly so a missing-curl environment gets a targeted error
        # instead of `set -e` surfacing a generic "command not found" on the
        # first curl invocation. Mirrors the sha256sum/shasum probe shape.
        if ! command -v curl >/dev/null 2>&1; then
            echo "error: release-download mode requires curl (install curl, or $SOURCE_BUILD_HINT)" >&2
            exit 1
        fi
        # jq reads the release manifest, and --latest-release's API response.
        if ! command -v jq >/dev/null 2>&1; then
            echo "error: release-download mode requires jq (install jq, or $SOURCE_BUILD_HINT)" >&2
            exit 1
        fi
        if [ "$mode" = "latest" ]; then
            # GitHub rate-limits unauthenticated API calls per source address,
            # and CI runners share addresses, so the feed request carries a
            # token when one is set: GH_TOKEN, then GITHUB_TOKEN, gh's own
            # precedence. The header reaches curl on a pipe from the printf
            # builtin (-H @-): never argv, where ps shows it, and never a
            # here-string, which bash before 5.1 (macOS's /bin/bash) backs with
            # a temp file. With no token the pipe carries no bytes.
            # [LAW:dataflow-not-control-flow] one request, the credential is a
            # value. [LAW:nothing-unseen] which one won is printed; the token
            # never is.
            credentials=none auth_header=
            for var in GH_TOKEN GITHUB_TOKEN; do
                if [ -n "${!var:-}" ]; then
                    credentials=$var auth_header="Authorization: Bearer ${!var}"
                    break
                fi
            done
            echo "Resolving the latest release from $REPO_LATEST_API (credentials: $credentials) ..."
            feed="$(printf '%s' "$auth_header" | curl -fsSL -H @- "$REPO_LATEST_API")" || {
                curl_status=$?
                echo "error: could not fetch $REPO_LATEST_API (credentials: $credentials)" >&2
                # 22 is curl's HTTP-error exit: GitHub answered with a status
                # curl's -S message above names, and only that status says why,
                # so the way out is offered against it. Any other exit is curl's
                # own failure (DNS, TLS, network), which its message names alone.
                case $curl_status:$credentials in
                    22:none) echo "       if GitHub answered 403, it rate-limited a request that carried no token: set GH_TOKEN or GITHUB_TOKEN; or name the tag with --from-release <tag>" >&2 ;;
                    22:*) echo "       if GitHub answered 401, it rejected the token in $credentials (expired, or meant for another host): unset or replace it; or name the tag with --from-release <tag>" >&2 ;;
                esac
                exit 1
            }
            # [LAW:parse-dont-validate] one step turns the feed into a tag or
            # refuses it: a body that is not JSON, or a tag_name that is
            # missing, null, or empty, all fail here naming the feed.
            release_tag="$(jq -er '.tag_name | strings | select(. != "")' <<<"$feed")" || {
                echo "error: could not resolve latest release tag from $REPO_LATEST_API" >&2
                exit 1
            }
            echo "Latest release: $release_tag"
        fi

        # Normalize the tag at the boundary: strip any leading `v` then
        # always prepend one. Idempotent — accepts both `v0.1.0` (canonical,
        # how the user reads tags on the Releases page) and `0.1.0` (what
        # they get from `git describe --abbrev=0 --tags` minus the prefix)
        # and produces the canonical v-prefixed form the rest of the script
        # speaks. Skipping this produces a 404 manifest URL when a user
        # passes `--from-release 0.1.0`: the URL path segment is the *tag*,
        # v-prefixed. [LAW:types-are-the-program] the
        # boundary normalizer makes the v-stripped input shape map to the
        # same canonical value as the v-prefixed input shape.
        release_tag="v${release_tag#v}"

        # Validate the normalized tag against the actual producer shape.
        # release-validate.yml derives the release version from the CHANGELOG's
        # newest `## [X.Y.Z]` heading (numeric semver only), so the only tags
        # ever published are exactly `vX.Y.Z`. Reject anything else BEFORE the
        # value flows into the
        # manifest URL — a `--from-release ../x` or an API response tainted
        # with path separators would otherwise request a path outside the
        # release's download directory.
        # [LAW:types-are-the-program] reject illegal tag shapes at the
        # boundary so downstream code can trust that release_tag is a
        # safe, expected canonical value.
        # [LAW:one-source-of-truth] exception: this is release-tags.sh's
        # pattern, copied because this mode runs piped from curl with no
        # checkout to source it from. TestReleaseModeAcceptsExactlyTheReleaseTags
        # holds the copy to the same accept-set.
        if [[ ! "$release_tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
            echo "error: release tag '$release_tag' is not a canonical semver release tag (expected vX.Y.Z)" >&2
            echo "       --from-release accepts only tags published by the release pipeline" >&2
            exit 1
        fi

        # [LAW:one-source-of-truth] The release's manifest lists the archives
        # it published, one per platform, with each archive's URL and SHA256 —
        # the same document lit upgrade installs from (release.HTTPResolver,
        # release.SelectArtifact), so this script names no archive itself.
        manifest_url="${REPO_DOWNLOAD_BASE}/${release_tag}/release-manifest.json"
        echo "Downloading $manifest_url ..."
        curl -fsSL -o "$tmp/release-manifest.json" "$manifest_url"
        platform="$goos/$goarch"
        artifact='first(.artifacts[] | select(.platform == $platform))'
        url="$(jq -r --arg platform "$platform" "$artifact | .url" "$tmp/release-manifest.json")"
        if [ -z "$url" ]; then
            echo "error: release $release_tag has no artifact for platform $platform (available: $(jq -r '[.artifacts[].platform] | join(" ")' "$tmp/release-manifest.json"))" >&2
            echo "       $SOURCE_BUILD_HINT" >&2
            exit 1
        fi
        expected="$(jq -r --arg platform "$platform" "$artifact | .sha256" "$tmp/release-manifest.json")"
        # The archive format is the artifact URL's suffix, as release.Installer
        # derives it (archiveFormatForURL).
        case "$url" in
            *.tar.gz) ext="tar.gz" ;;
            *.zip) ext="zip" ;;
            *)
                echo "error: release $release_tag lists $url for $platform, which is neither a .tar.gz nor a .zip archive" >&2
                exit 1
                ;;
        esac
        # Probe the extractor for the chosen ext explicitly so a missing
        # tool gets a targeted install hint instead of `set -e` surfacing
        # a generic "command not found" later. Mirrors the curl probe shape.
        case "$ext" in
            tar.gz)
                if ! command -v tar >/dev/null 2>&1; then
                    echo "error: release-download mode requires tar to extract '${ext}' archives" >&2
                    exit 1
                fi
                ;;
            zip)
                if ! command -v unzip >/dev/null 2>&1; then
                    echo "error: release-download mode requires unzip to extract '${ext}' archives (install unzip in your Git Bash/MSYS environment)" >&2
                    exit 1
                fi
                ;;
        esac
        # The download's file name here is fixed, not the URL's: a manifest
        # URL is never trusted as a path inside the temp directory.
        archive="release-archive.$ext"
        echo "Downloading $url ..."
        curl -fsSL -o "$tmp/$archive" "$url"

        # sha256sum (GNU coreutils / Linux) or shasum -a 256 (Perl / macOS).
        # Fail loudly with a specific error if neither is present, rather than
        # letting `set -e` surface the second tool's "command not found" —
        # that lower-level error doesn't tell the operator what to install.
        if command -v sha256sum >/dev/null 2>&1; then
            actual="$(sha256sum "$tmp/$archive" | awk '{print $1}')"
        elif command -v shasum >/dev/null 2>&1; then
            actual="$(shasum -a 256 "$tmp/$archive" | awk '{print $1}')"
        else
            echo "error: install.sh release-download mode requires either 'sha256sum' (GNU coreutils) or 'shasum' (Perl, default on macOS)" >&2
            echo "       install one of those tools, or $SOURCE_BUILD_HINT" >&2
            exit 1
        fi
        if [ "$actual" != "$expected" ]; then
            echo "error: SHA256 mismatch for $url" >&2
            echo "  expected: $expected" >&2
            echo "  actual:   $actual" >&2
            exit 1
        fi
        echo "Checksum OK."

        # Validate the archive's structure BEFORE extracting. The checksum
        # verifies content integrity but NOT structural safety — a compromised
        # release artifact could carry path-traversal entries (`../`, absolute
        # paths) or non-regular entries (symlinks pointing outside $tmp,
        # hardlinks, devices) that escape extraction. goreleaser produces a
        # FLAT archive of regular files only (`lit` + LICENSE* + README*); we
        # enforce that accept shape at the boundary so the extraction body can
        # assume a safe input. [LAW:types-are-the-program] reject illegal
        # archive shapes by construction rather than guarding inside extraction.
        #
        # Pipe-into-while would run the loop in a subshell; `exit 1` would not
        # terminate the installer. Capture the listing first, then iterate via
        # a here-string so the loop runs in the main shell.
        case "$ext" in
            tar.gz)
                # Names must be flat: no `/`, no `..`, no leading `/`.
                entries="$(tar -tzf "$tmp/$archive")"
                while IFS= read -r name; do
                    [ -z "$name" ] && continue
                    case "$name" in
                        .|..|*/*)
                            echo "error: archive entry has unsafe path: $name" >&2
                            exit 1 ;;
                    esac
                done <<< "$entries"
                # Types must be regular files only. Both GNU and BSD `tar
                # -tvzf` emit the file-type char in column 1: `-` regular,
                # `l` symlink, `h` hardlink, `d` directory.
                verbose="$(tar -tvzf "$tmp/$archive")"
                while IFS= read -r line; do
                    [ -z "$line" ] && continue
                    case "${line:0:1}" in
                        -) ;;
                        *)
                            echo "error: archive contains non-regular entry: $line" >&2
                            exit 1 ;;
                    esac
                done <<< "$verbose"
                ;;
            zip)
                # Flat-name check rejects the realistic path-traversal vector
                # (Zip Slip). `*\\*` rejects backslash separators that some
                # producers emit even though POSIX zip uses `/`.
                entries="$(unzip -Z1 "$tmp/$archive")"
                while IFS= read -r name; do
                    [ -z "$name" ] && continue
                    case "$name" in
                        .|..|*/*|*\\*)
                            echo "error: archive entry has unsafe path: $name" >&2
                            exit 1 ;;
                    esac
                done <<< "$entries"
                ;;
        esac

        # Extract into the temp dir; goreleaser archives contain a top-level
        # `lit` (or `lit.exe` on windows) binary.
        if [ "$ext" = "tar.gz" ]; then
            tar -xzf "$tmp/$archive" -C "$tmp"
        else
            unzip -q "$tmp/$archive" -d "$tmp"
        fi
        # Reject a symlink at the binary path — `-f` (and the subsequent
        # `chmod +x`) follow symlinks, so a malicious archive containing
        # `lit` as a symlink could redirect the chmod onto an arbitrary
        # path the extractor's user can write to. The tar-path entry
        # validator already rejects non-regular entries by file-type char;
        # this is the parallel guard for the zip path (and a belt-and-braces
        # check for tar). [LAW:no-silent-failure] reject the unsafe shape
        # explicitly instead of acting on it.
        if [ -L "$tmp/$BIN_NAME" ]; then
            echo "error: extracted '$BIN_NAME' is a symlink; archive rejected" >&2
            exit 1
        fi
        if [ ! -f "$tmp/$BIN_NAME" ]; then
            echo "error: extracted archive did not contain a '$BIN_NAME' binary" >&2
            exit 1
        fi
        # Zip's mode bits aren't reliably preserved (the windows path uses
        # `unzip`, and even POSIX tar archives can lose +x under restrictive
        # umask), so set the executable bit before the shared version check
        # below runs the binary. mingw/msys bash treats `chmod +x` on `.exe`
        # as a no-op without erroring.
        chmod +x "$tmp/$BIN_NAME"
        ;;
esac

# The staged binary must run before it replaces the installed one: a build or
# download that cannot report its own version leaves any working lit in place,
# and the script says nothing was installed after the binary's own error. One
# message, true on a first install and on an upgrade. Running it is also the
# one executability check every mode shares. [LAW:no-silent-failure]
# [LAW:single-enforcer]
if ! staged_version="$("$tmp/$BIN_NAME" version)"; then
    echo "error: the newly staged lit failed to run 'lit version'; nothing was installed at $TARGET_DIR/$BIN_NAME" >&2
    exit 1
fi
mv -f "$tmp/$BIN_NAME" "$TARGET_DIR/$BIN_NAME"

# Stale `lnks` symlink/binary from previous installs is removed; `lit` is the
# only entrypoint.
rm -f "$TARGET_DIR/lnks" "$TARGET_DIR/lnks.exe"

# Detect any *other* `lit` on PATH that we did NOT just overwrite — those are
# the stale binaries that cause "the fix landed but the bug came back" reports.
# Compare realpath-resolved candidates against the realpath of the just-
# installed binary; if $TARGET_DIR happens to live under a symlinked PATH
# entry (e.g. /usr/local/bin -> /opt/homebrew/bin on macOS), the literal
# "$TARGET_DIR/lit" string would never match the canonicalized candidate
# and the binary we just wrote would be flagged stale.
# [LAW:types-are-the-program] both sides of the comparison are canonical
# absolute paths, so "is this the same file?" is well-defined.
INSTALLED_REAL="$(realpath_compat "$TARGET_DIR/$BIN_NAME")"
STALE=()
IFS=':' read -r -a PATH_ENTRIES <<< "$PATH"
for dir in "${PATH_ENTRIES[@]}"; do
    [ -z "$dir" ] && continue
    candidate="$dir/$BIN_NAME"
    [ -x "$candidate" ] || continue
    real="$(realpath_compat "$candidate")"
    if [ "$real" != "$INSTALLED_REAL" ]; then
        STALE+=("$candidate")
    fi
done

echo "Installed lit -> $TARGET_DIR/$BIN_NAME"
echo "$staged_version"
if [ "${#STALE[@]}" -gt 0 ]; then
    echo
    echo "WARNING: other 'lit' binaries found on PATH that were NOT updated:"
    for s in "${STALE[@]}"; do echo "  $s"; done
    echo "Remove them or shadow them, or future fixes will not reach the binary you actually run."
fi
