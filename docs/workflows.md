# Workflows

Workflows are guidance you write yourself, which `lit` injects into its own output at
declared moments in the work lifecycle — a ticket entering `plan`, its work
moving into `review`, a `lit done` closing one, an agent viewing the backlog. One definition is a markdown file with YAML
frontmatter: the frontmatter says when to fire, the body says what to inject. Nothing
here is enforced. A definition only adds text to what a command already prints; it
never blocks or gates anything.

A definition fires on a label the ticket carries, a status it enters or leaves, a
semantic event a command dispatched, or any combination of the three. Because
definitions bind to events rather than to command names, a command can be renamed
without breaking guidance somebody wrote a year ago.

Definitions are found in four layers: `.lit/workflows/` in the repository, checked in
and shared with the team; a `workflows/` directory under your own `lit` config; each
directory listed in `LIT_WORKFLOW_PATH`; and the defaults shipped inside the binary.
The nearest layer wins outright — a project file replaces a global, path or embedded one
carrying the same id whole, never field by field — so customizing the guidance `lit`
ships with means copying that definition down into the repository and editing it there.

A Claude Code plugin ships definitions of its own in a directory of the plugin and
registers it from a SessionStart hook:

```json
{"hooks": {"SessionStart": [{"hooks": [{"type": "command",
  "command": "lit workflows register \"${CLAUDE_PLUGIN_ROOT}/workflows\""}]}]}}
```

`lit workflows register` adds the directory to `LIT_WORKFLOW_PATH` for the rest of the
session, so the plugin's definitions fire in exactly the sessions the plugin is enabled
in, read from its current install. Disabling or uninstalling the plugin takes them away,
and a project or global file with the same id overrides or switches one off. `lit` ships `done`, which fires on `lit done`, and
one definition for entering each active status of the default set — `phase-plan`,
`phase-impl`, `phase-review`, `phase-merge`, bound to `plan`, `impl`, `review` and
`merge` — that names the command recording the work's next move.

Run `lit workflows --help` for the rest: the frontmatter keys and what a minimal
definition looks like, how the three activation dimensions combine (alternatives within
one dimension, all-of across them), the full catalog of events and which command
dispatches each one today, and what the `show`, `edit`, `dry-run` and `register`
subcommands do.
`lit workflows edit <id-or-point>` is how you start a new definition or override a
shipped one; it scaffolds the file and prints its path.

Run `lit workflows` with no arguments to see the lifecycle spine of the repository
you're in: every event, state and label anything is bound to, the definitions active at
each point, the layer each one resolved from, and a warnings section listing the files
that loaded but can never fire.

If you used the `guidance-<action>-<phase>.md` templates from earlier `lit` versions,
workflows replace them — the same idea of injecting text at a moment in the lifecycle,
now declarative, user-authored, and not tied to a fixed set of command names.
