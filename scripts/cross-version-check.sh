#!/usr/bin/env bash
# cross-version-check.sh — proves a published release still works on a store
# this tree stepped down to it (design-docs/schema-reversibility.md, "How it is
# proven"). The round-trip gate proves our own Down SQL against our own Up; this
# is the one check that runs the code that actually shipped.
#
#   1. Build this tree as a release: Origin=release, so it may raise a remote,
#      and ReleasedSchema=carried, so its released ceiling is its own registry
#      max. The stamps live here and nowhere else, so every caller proves the
#      same binary. [LAW:one-source-of-truth] Only goreleaser otherwise claims
#      release provenance; this binary lives in a temporary directory removed
#      on exit, so no one ever runs it as an installed lit.
#   2. Pick the target: the newest published release whose registry max is
#      below this tree's. "The previous release" alone can carry the same max as
#      the tree, which would step down nothing and leave a Down fixed in place
#      unproven; the newest release below steps across every migration the tree
#      adds, and always across the newest Down.
#   3. Fill a workspace with a row in every table a Down reads, push it to a
#      local remote, export it, and `lit downgrade --schema --remote` it to the
#      target.
#   4. Run the release against it, in the stepped store and in a fresh clone of
#      the remote: read, write, sync.
#   5. Lift the hold and raise the store with this tree, export it and a fresh
#      clone of the remote, and compare: each export must equal the first one
#      plus exactly the ticket the release wrote.
#   6. Run both beside each other on the remote this tree raised, with no step
#      down, as checkouts that upgrade one at a time do: the release pulls this
#      tree's writes into the store it already has, writes and pushes; both
#      write before seeing the other's write and this tree merges them; this
#      tree pushes past a small history bound, re-rooting and collecting the
#      remote, and the release follows. After each of this tree's pushes the
#      remote holds only the refs lit writes.
#
# Any failure exits non-zero. Needs git, go (and the cgo flags the engine
# needs), gh (authenticated; downloads the release), jq, and the repository's
# release tags (a full-history checkout).
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/release-tags.sh
. "$root/scripts/release-tags.sh"
# shellcheck source=scripts/cgo-env.sh
. "$root/scripts/cgo-env.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fail() {
    echo "::error::cross-version-check: $*" >&2
    exit 1
}

# schema_max prints a registry's highest version: this tree's for "", else the
# tag's. One reader, migrations.ParseRegistry, reads both.
schema_max() { (cd "$root" && "$work/schema-release-check" -schema-max "$1"); }

# --- 1. the candidate -------------------------------------------------------
pkg=github.com/promptctl/links-issue-tracker/internal/version
candidate="$work/candidate/lit"
(cd "$root" && go build -ldflags "-X $pkg.Origin=release -X $pkg.ReleasedSchema=carried" -o "$candidate" ./cmd/lit)
(cd "$root" && go build -o "$work/schema-release-check" ./tools/schema-release-check)
tree_max="$(schema_max "")"

# --- 2. the target release --------------------------------------------------
tag=""
target=""
while read -r candidate_tag; do
    max="$(schema_max "$candidate_tag")"
    if [ "$max" -lt "$tree_max" ]; then
        tag="$candidate_tag"
        target="$max"
        break
    fi
done < <(cd "$root" && git tag --list | { grep -E "$RELEASE_TAG_ERE" || [ $? -eq 1 ]; } | sort -rV)
[ -n "$tag" ] || fail "no release tag carries a schema below this tree's v$tree_max; fetch the tags (a full-history checkout)"
echo "cross-version-check: tree schema v$tree_max, stepping down to $tag at v$target"

case "$(uname -s)_$(uname -m)" in
    Linux_x86_64) platform=linux_amd64 ;;
    Linux_aarch64) platform=linux_arm64 ;;
    Darwin_arm64) platform=darwin_arm64 ;;
    Darwin_x86_64) platform=darwin_amd64 ;;
    *) fail "no release archive for $(uname -s) $(uname -m)" ;;
esac
archive="lit_${tag#v}_${platform}.tar.gz"
mkdir -p "$work/release"
gh release download "$tag" --repo promptctl/links-issue-tracker --dir "$work/release" --pattern "$archive" --pattern checksums.txt
(cd "$work/release" && awk -v a="$archive" '$2 == a' checksums.txt | shasum -a 256 -c -)
tar -xzf "$work/release/$archive" -C "$work/release" lit
previous="$work/release/lit"

# --- 3. a filled workspace, stepped down ------------------------------------
# The fixture sees none of the caller's lit config, state or session: both
# binaries read config from and log events to $work alone, and every command
# names its actor with --by. Auto-sync is off so no detached worker outlives a
# command and contends with the next one for the store.
while IFS= read -r name; do unset "$name"; done < <(compgen -e | grep -E '^(LIT|LINKS|LNKS)_' || true)
unset CLAUDE_CODE_SESSION_ID
export XDG_CONFIG_HOME="$work/config" XDG_STATE_HOME="$work/state"
export LIT_DISABLE_AUTO_SYNC=1
# Nor the caller's git config: no signing prompt, hooks path or template.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
# CI never writes to the lit tracker. Every command that writes a remote runs
# through fenced, which first proves the checkout's origin is the throwaway
# remote; TestNoCIJobWritesToTheTracker holds every such line to it.
fenced() {
    [ "$(git remote get-url origin)" = "$work/remote.git" ] ||
        fail "refusing to write $(pwd)'s origin: it is not the fixture's throwaway remote"
    "$@"
}
git init -q --bare "$work/remote.git"
git clone -q "$work/remote.git" "$work/producer" 2>/dev/null
cd "$work/producer"
git config user.email ci@example.invalid
git config user.name cross-version-check
echo seed > readme.md
git add readme.md
git commit -qm seed
fenced git push -q origin HEAD
seed_branch="$(git symbolic-ref --short HEAD)"
"$candidate" init --skip-hooks

first_word() { awk '{print $1; exit}'; }
epic="$("$candidate" new --type epic --title epic --topic demo --by ci | first_word)"
other_epic="$("$candidate" new --type epic --title other-epic --topic demo --by ci | first_word)"
planned="$("$candidate" new --title planned --topic demo --parent "$epic" --lane a --labels x,y --plan "the plan" --by ci | first_word)"
open="$("$candidate" new --title open --topic demo --parent "$epic" --lane b --by ci | first_word)"
duplicate="$("$candidate" new --title duplicate --topic demo --parent "$epic" --by ci | first_word)"
blocked="$("$candidate" new --title blocked --topic demo --parent "$other_epic" --by ci | first_word)"
purged="$("$candidate" new --title purged --topic demo --parent "$other_epic" --by ci | first_word)"
digest="$("$candidate" show "$planned" | sed -n 's/.*digest \([0-9a-f]*\)).*/\1/p')"
[ -n "$digest" ] || fail "could not read the plan digest of $planned"
# Their stdout is guidance for an agent; a failure still prints on stderr.
{
    "$candidate" dep add "$blocked" --blocked-by "$planned" --by ci
    "$candidate" dep add "$duplicate" --related-to "$open" --by ci
    "$candidate" comment add "$planned" --body "a comment" --by ci
    "$candidate" verdict "$planned" pass --plan "$digest" --law one-source-of-truth --by ci
    "$candidate" start "$planned" --by ci
    "$candidate" done "$planned" --by ci
    "$candidate" close "$duplicate" --resolution duplicate --of "$open" --by ci
    "$candidate" purge "$purged" --yes --by ci
    mkdir -p .lit
    printf '[sync]\ncadence = "on-push"\n' > .lit/config.toml
    git add .lit/config.toml
    git commit -qm "project config"
    "$candidate" config apply --by ci
} >/dev/null
fenced "$candidate" sync push --set-upstream
"$candidate" export > "$work/before.json"
# A table the fixture leaves empty would pass the comparison below vacuously.
empty="$(jq -r 'to_entries[] | select((.value | type) == "array" and (.value | length) == 0) | .key' "$work/before.json")"
[ -z "$empty" ] || fail "the fixture leaves exported tables empty, so a Down could drop them unseen: $empty"
fenced "$candidate" downgrade --schema "$target" --remote origin

# --- 4. the release reads, writes and syncs ---------------------------------
# The release's `new` predates --by; with no session id it records its default
# actor.
"$previous" ls
"$previous" show "$open"
written="$("$previous" new --title written-by-the-release --topic demo --parent "$epic" | first_word)"
[ -n "$written" ] || fail "$tag created no ticket"
fenced "$previous" sync push
git clone -q "$work/remote.git" "$work/consumer"
(cd "$work/consumer" && "$previous" init --skip-hooks && "$previous" show "$written")

# --- 5. back up, and compare ------------------------------------------------
# upgrade only lifts the hold; the export is the migrating open that raises the
# store, and the push after it is the one that raises the remote.
fenced "$candidate" upgrade --remote origin
"$candidate" export > "$work/after.json"
fenced "$candidate" sync push
# The raise reached the remote. The release reads a fresh clone's goose log
# with lifeboat dump, which never migrates, and the release could not raise it
# past v$target anyway, so what it reads is what the remote holds.
git clone -q "$work/remote.git" "$work/stale"
remote_schema="$(cd "$work/stale" && "$previous" init --skip-hooks >/dev/null 2>&1 &&
    "$previous" lifeboat dump | jq '[.tables[] | select(.name == "goose_db_version") | .rows[][1]] | max')"
[ "$remote_schema" = "$tree_max" ] ||
    fail "the remote is at schema v$remote_schema after the raise, not v$tree_max"
# And the remote holds the same store: a fresh clone exports it.
git clone -q "$work/remote.git" "$work/raised"
(cd "$work/raised" && "$candidate" init --skip-hooks >/dev/null && "$candidate" export) > "$work/raised.json"

# The release's write is removed from the second export by its id; what is left
# must equal the first export. exported_at is when, not what, and workspace_id
# names the checkout `init` wrote, not the store it holds.
normalize='del(.exported_at, .workspace_id)
  | .issues |= map(select(.id != $w))
  | .events |= map(select(.issue_id != $w))
  | .comments |= map(select(.issue_id != $w))
  | .labels |= map(select(.issue_id != $w))
  | .relations |= map(select(.src_id != $w and .dst_id != $w))'
for raised in after raised; do
    # The release's write is itself proven: its row, its parent link, its history.
    jq -e --arg w "$written" --arg e "$epic" '
        (.issues | any(.id == $w and .title == "written-by-the-release" and .topic == "demo"))
        and (.relations | any(.src_id == $w and .dst_id == $e))
        and (.events | any(.issue_id == $w))' "$work/$raised.json" >/dev/null ||
        fail "the ticket $tag wrote ($written) lost its row, parent link or history in the $raised export"
    if ! diff -u <(jq -S --arg w "$written" "$normalize" "$work/before.json") \
        <(jq -S --arg w "$written" "$normalize" "$work/$raised.json"); then
        fail "stepping down to $tag and back up changed the $raised export (diff above)"
    fi
done

# --- 6. side by side at this tree's schema ----------------------------------
# remote_holds_only_lits_refs checks the remote holds what lit writes there and
# nothing else: the seed branch and the data ref. A git remote's store can push
# a visible info branch of its own; lit opens every one with it off.
remote_holds_only_lits_refs() {
    local want got
    want="$(printf 'refs/dolt/data\nrefs/heads/%s\n' "$seed_branch" | sort)"
    got="$(git --git-dir "$work/remote.git" for-each-ref --format='%(refname)' | sort)"
    [ "$got" = "$want" ] || fail "after $1 the remote holds refs [${got//$'\n'/ }]; want exactly [${want//$'\n'/ }]"
}
remote_holds_only_lits_refs "this tree raised it"

# The release pulls this tree's write into the store it already has.
from_tree="$("$candidate" new --title written-by-the-tree --topic demo --parent "$epic" --by ci | first_word)"
fenced "$candidate" sync push
remote_holds_only_lits_refs "this tree's push"
cd "$work/consumer"
fenced "$previous" sync pull
"$previous" show "$from_tree" >/dev/null || fail "$tag cannot read the ticket this tree pushed ($from_tree)"
from_release="$("$previous" new --title written-beside-the-tree --topic demo --parent "$epic" | first_word)"
[ -n "$from_release" ] || fail "$tag created no ticket beside this tree"
fenced "$previous" sync push

# Each writes before seeing the other's write; this tree merges the two.
cd "$work/producer"
tree_side="$("$candidate" new --title tree-side --topic demo --parent "$epic" --by ci | first_word)"
cd "$work/consumer"
release_side="$("$previous" new --title release-side --topic demo --parent "$epic" | first_word)"
fenced "$previous" sync push
cd "$work/producer"
fenced "$candidate" sync pull
fenced "$candidate" sync push
remote_holds_only_lits_refs "this tree's merge"
for id in "$from_release" "$release_side"; do
    "$candidate" show "$id" >/dev/null || fail "this tree lost $tag's ticket $id in the merge"
done
cd "$work/consumer"
fenced "$previous" sync pull
for id in "$tree_side" "$release_side"; do
    "$previous" show "$id" >/dev/null || fail "$tag cannot read $id after pulling this tree's merge"
done

# This tree's push past a small bound re-roots the branch and collects the
# remote; the release follows the re-root and still reads every ticket.
cd "$work/producer"
printf '[sync.history_bound]\nre_root_at = 2\nkeep = 1\n' >> .lit/config.toml
git commit -qam "a small history bound"
"$candidate" config apply --by ci >/dev/null
bounded="$("$candidate" new --title past-the-bound --topic demo --parent "$epic" --by ci | first_word)"
fenced "$candidate" sync push
remote_holds_only_lits_refs "this tree's push past the bound"
jq -se '[.[] | select(.event == "lit sync push")] | last | .occurrences["history_bound.records"] // []
    | any(."history_bound.fired" == true and ."history_bound.error" == null and ."remote_gc.outcome" == "replaced")' \
    "$XDG_STATE_HOME/links-issue-tracker/events.jsonl" >/dev/null ||
    fail "this tree's push past the bound did not re-root the branch and collect the remote"
cd "$work/consumer"
fenced "$previous" sync pull
for id in "$from_tree" "$from_release" "$tree_side" "$release_side" "$bounded"; do
    "$previous" show "$id" >/dev/null || fail "$tag cannot read $id after following this tree's re-root"
done
echo "cross-version-check: $tag reads, writes and syncs a store stepped down from v$tree_max to v$target, and the raise back loses nothing"
echo "cross-version-check: $tag and this tree share the remote at v$tree_max: each reads the other's writes, this tree merges theirs, and $tag follows this tree's re-root"
