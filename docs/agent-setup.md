# lit for agents — install, set up, and work

Audience: an AI coding agent being onboarded to use `lit` (`links-issue-tracker`) in a
project. This is the setup-and-orientation doc. For the live, authoritative command
reference, run `lit quickstart` once `lit` is installed — this guide complements it, it
does not replace it.

You should be able to follow every step here without asking a human. Every command below
is real and behaves as written.

## 1. Check whether lit is already available

```sh
lit version
```

- Prints a version and `schema versions supported: ...` → `lit` is installed. Skip to step 3.
- `command not found` → install it (step 2).

## 2. Install lit

`lit` ships **prebuilt, self-contained binaries** — no Go toolchain, no system ICU/zstd, and
no `dolt` CLI needed at runtime (the storage engine is compiled into the binary). Install the
latest release onto your `PATH`:

```sh
curl -fsSL https://raw.githubusercontent.com/promptctl/links-issue-tracker/master/scripts/install.sh | bash -s -- --latest-release
```

This downloads the binary for your OS/architecture, checksum-verifies it, installs it to a
directory already on your `PATH` (or `~/.local/bin`), and warns if any *other* `lit` on
`PATH` would shadow it. If it warns, remove the stale binaries — otherwise the `lit` you run
will not be the one you installed. Needs `curl`, `tar`, `jq`; on Windows run it from Git
Bash. Verify:

```sh
lit version
```

If there's no prebuilt archive for your platform, or you're developing `lit` itself, build
from source instead (needs the **Go toolchain** and a git checkout):

```sh
git clone https://github.com/promptctl/links-issue-tracker
cd links-issue-tracker
./scripts/install.sh        # no flags = build from source
```

On macOS the source build links keg-only Homebrew ICU/zstd; install them first with
`brew install icu4c@78 zstd` (or run `just setup` once). `install.sh` wires the cgo
paths for you. Full matrix, manual download, version pinning, and the macOS ICU/zstd
build notes are in [introduction/installation.md](introduction/installation.md).

The source build installs only a tree whose schema a published release supports. It prints
the comparison it made, and refuses when the newest `vX.Y.Z` tag lacks one of the tree's
migrations with the same Up, or when the checkout has no release tag. Every lit carries a
released-schema ceiling (see section 6), so a binary built from a tree no release supports
does not migrate an existing workspace or push an unreleased schema.

## 3. Initialize the workspace (once per clone)

Run this from inside the target repository:

```sh
lit init
```

This creates the issue store under `$(git rev-parse --git-common-dir)/links/`. Agents learn
to run `lit quickstart` from the plugin's `quickstart` skill. If the repo's remote already carries `lit` ticket data, `init` adopts
that backlog automatically, so a fresh clone starts with the project's real tickets
rather than an empty store. Useful flags:

- `--skip-hooks` — don't install the git sync hook
- `--prefix <prefix>` — set the issue ID prefix instead of deriving it from the repository
  directory name. Required in a repository whose name yields no valid prefix (fewer than
  three characters once punctuation is normalized away, so `ab` or `___`).

Already initialized? `lit init` is safe to run again; it reconciles the sync hook.

To install the per-clone sync automation separately:

```sh
lit hooks install
```

## 4. Install the `/next` skill (optional, recommended)

`lit init` sets up the workspace's data and docs, but the `/next` skill — the slash
command that pulls and starts the next ticket — ships separately, from the `lit`
Claude Code plugin declared at this repo's own root
(`.claude-plugin/marketplace.json`, plugin `claude-plugin/`). Install commands and
the team-wide `.claude/settings.json` wiring are in the main README's
[Claude Code plugin section](https://github.com/promptctl/links-issue-tracker#claude-code-plugin)
— that's the canonical copy; install the plugin once and `/next` (namespaced
`/lit:next`) is available in every session. A ticket's plan is law-reviewed by a
reviewer with a fresh context, such as a subagent, following `lit quickstart review`;
it records the verdict with `lit verdict`.

## 5. The core work loop

In a repo that's already set up, **your first action is always:**

```sh
lit quickstart
```

It prints the current, authoritative workflow. The loop it describes is:

```sh
lit next                  # the top workable ticket, ready to start (or: lit backlog for the ranked queue)
lit show <id>             # read the full ticket before you touch code
lit start <id>            # claim it (moves it to its first active status, assigns it to you)
# ...do the work...
lit comment add <id> --body "Starting: <plan>"   # leave a trail as you go
lit done <id>             # finish — closes the ticket and prints follow-up capture guidance
```

`lit done <id>` closes the ticket and prints post-close guidance: a prompt to capture, while
context is fresh, anything the next agent needs (follow-ups, comments on adjacent tickets).
Verifying the work is correct belongs *before* the merge — in CI and PR review — not in this
post-merge close, which runs after the change has already landed.

Other commands you'll need:

```sh
lit new --title "..." --topic <slug> --type task|bug|feature|chore|epic --parent <epic-id>   # --parent is required for every type but epic
lit close <id>            # close without finishing (wontfix / obsolete / duplicate)
lit doctor [--fix]        # health check; run --fix yourself before escalating any error
```

## 6. Things that will bite you

- **The store you see depends on your current directory.** `lit` selects the database from
  `git rev-parse --git-common-dir` of your cwd. If you `cd` into a different repo (or a
  nested checkout), you are silently looking at a *different* backlog. If `lit ls` shows
  tickets you don't recognize, check where you are: `lit workspace`.
- **A stale binary lies.** If a documented `lit` subcommand prints an unrelated usage error,
  the installed binary is older than the source. Rebuild it onto your `PATH` from the
  checkout with `./scripts/install.sh` — the same command section 2 uses, and what
  `just install` runs if you have `just`. Use either rather than a bare
  `go build -o "$(which lit)" ./cmd/lit`: both stamp the build date and provenance and a
  bare `go build` stamps neither, and a binary built without them cannot tell you its own
  age, so `lit next` and `lit backlog` lose the warning that would have caught this for
  you next time.
- **No lit moves a workspace to a schema no release carries.** Every binary carries a
  released-schema ceiling: a release, the schema it embeds; `just build` and `install.sh`,
  the highest migration in the newest local `vX.Y.Z` tag; a bare `go build`, 0. lit refuses
  to migrate an existing workspace past that ceiling and refuses to push a commit whose
  schema is above it, to any remote. Creating a store is not bounded: a new store is created at the
  binary's full schema. So a binary built from a tree with an unreleased migration runs only
  in a scratch workspace (`lit init` in a temporary git repo), and must never create a store
  inside a real repo, where it would write a schema no release carries into the
  `.git/links/dolt` every checkout of that repo shares. `lit version` prints the ceiling and
  where it came from.

## 7. Finishing

Always commit your code changes. A ticket is done when the work is validated, reviewed, and
merged — not merely when the code compiles. When in doubt, leave the ticket active
and report status rather than closing it prematurely.

---

See also: the human-facing [README](https://github.com/promptctl/links-issue-tracker#readme) and `lit quickstart` (the live command
reference, which always reflects the installed binary).
