Managing existing tickets (lit)

Update fields: `lit update <issue-id> --title "..." --description "..." --priority urgent [--labels a,b]`
Update many at once: `lit import --path <file.yaml>` with an `id:` in each YAML document
selects that ticket for the same field patch `lit update` applies — run `lit import --help`
for the format.
Rerank: `lit rank <id> [--top] [--bottom] [--above <other-id>] [--below <other-id>]`
Block/unblock: `lit label add <id> needs-design` / `lit label rm <id> needs-design` (on an epic it blocks every ticket beneath it; `lit start --help` lists every reason a ticket is blocked)
Wait on an outside event: `lit label add <id> external` when the ticket's resolution is an event outside this repository (an upstream fix, a vendor release); name the event and how to re-check it in the description, make whatever waits on it blocked by it with `lit dep add <waiting-id> --blocked-by <id>`, and close it with `lit done <id>` once the event has happened; `lit next` passes it over even in progress, but if you had already started it, `lit open <id>` puts it back to open, since nobody is working it
Focus a goal: `lit label add <id> focus` narrows what `lit backlog` lists, and the pool `lit next` picks a NEW ticket from, to the goal's unfinished prerequisite chain (membership only — blocked items stay blocked, and rank still orders what is left); work in this checkout's lanes and the rest of their epics is still routed to first by `lit next` and listed by `lit backlog` even when it is off the path, so focus decides where a fresh start goes, never whether your own in-flight work is still yours; `--all` on either command ignores the scope for one run, and `lit label rm <id> focus` lifts it
Set parent: `lit parent set --child <child-id> --parent <parent-id>`
Set dependency: `lit dep add <waiting-id> --blocked-by <blocker-id>` — the command reads as the edge: the first issue waits until the second closes (refused between an epic and any issue beneath it, or between two non-epic issues directly under the same epic — within one epic, rank is the ordering signal; `lit dep --help` gives the whole rule; blocking an epic holds back every issue under it except one the blocker itself waits on)
Set related: `lit dep add <issue-id> --related-to <peer-id>`
Add comment: `lit comment add <issue-id> --body "Starting: <plan>"`; a long or multi-paragraph body goes in a file passed as `--body-file <path>` (or `--body-file -` to read stdin), so no shell quoting touches it — `--description-file` and `--prompt-file` do the same for `lit new`, `lit followup` and `lit update`
