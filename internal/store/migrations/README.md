# Migration registry — `+goose Down` discipline

Every `*.sql` file in this directory is part of the goose changeset registry
that defines lit's schema. The bytes embedded here ARE the schema lit produces;
there is no parallel schema authority.

## The invariant

**Every migration in this directory ships a tested `+goose Down` section.**

This is a non-negotiable architectural invariant of the lit-downgrade pipeline
(see `lit downgrade` / epic `links-downgrade-t244`). The pipeline commits to
**lossless downgrade**: stepping a workspace back to an earlier schema version
must preserve user data. Lossless is impossible without inverse migrations.
Hence: every Up has a Down, in the same file.

Two CI gates enforce the invariant — neither alone is sufficient:

| Gate                                       | Lives in                                                  | What it proves                                                                               |
| ------------------------------------------ | --------------------------------------------------------- | -------------------------------------------------------------------------------------------- |
| `TestEveryMigrationHasDownSection`         | `internal/store/migrations/down_section_test.go`          | Static: every `*.sql` contains a `-- +goose Down` marker followed by at least one statement. |
| `TestEveryMigrationRoundTripsLosslessly`   | `internal/store/migration_round_trip_test.go`             | Runtime: every Down from v2 up restores the schema and, after Up, the data it started from.   |

A Down that runs but loses data is worse than no Down: the registry would
claim a downgrade the runtime cannot deliver.

## Writing a new migration

1. Create `NNNNN_<short-name>.sql` where `NNNNN` is the next free zero-padded
   number. The baseline is `00001_baseline.sql` (frozen — see header
   comment in that file).
2. Write the `+goose Up` section: the forward-direction schema change.
3. Write the `+goose Down` section: the inverse. It MUST contain at least one
   real SQL statement and that statement MUST execute cleanly when goose runs
   it against a workspace that has just had the Up applied, and it MUST be
   lossless (see "The lossless contract" below).
4. Add a seed, `internal/store/testdata/migration_seeds/<same file name>`: SQL
   that fills a store at your version, covering every table your Up or Down
   reads or rewrites, user data in the structures you add included. The
   round-trip gate fails by name until it exists.
5. Pin the hash of the file's Up section in `pinnedVersionContent`
   (`version_reuse_test.go`), in this same PR. `TestReleasedMigrationsAreContentPinned`
   fails until you do, and its message prints the exact line to add. This is what
   makes the version number's Up immutable from release forward — see
   "Released migrations are Up-frozen" below.

A skeleton, for a column whose every value is derivable from data the version
below already holds, so dropping it loses nothing:

```sql
-- +goose Up
-- +goose StatementBegin
ALTER TABLE issues ADD COLUMN is_closed BOOLEAN NOT NULL DEFAULT FALSE;
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE issues SET is_closed = (status = 'closed');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE issues DROP COLUMN is_closed;
-- +goose StatementEnd
```

A column that holds new user data needs a stash in its Down; see below.

## A migration that changes a write rule

A migration can change what may be written: v7 put every ticket inside a
container, and a lit older than v7 still creates tickets with no parent in a
store v7 migrated. Such a change is split in two.

- The **expand**, an ordinary forward migration, makes every writer write the
  new shape while the store still accepts the old one.
- The **contract**, a later file, enforces the new shape with constraints. It
  is named `<version>_contract_<name>.sql`, numbered in the same space as
  forward migrations, and names its expand on its first line:

  ```sql
  -- lit:contract expand=12
  -- +goose Up
  ...
  -- +goose Down
  ...
  ```

No open applies a contract: the forward chain runs on every open without it,
so a contract a remote has not taken never makes a later migration wait. A
contract reaches a store through its own goose provider and version table
(`lit_contract_version`), applied by a `lit sync push` from a release lit once
its gate passes, and reverted by `lit downgrade` (`internal/store/schema_contract.go`).

A contract changes no column, since a lit that carries its expand syncs onto
a contracted store by replaying the columns it knows. That is judged by what
it does, never by its text: applying it compares every table's columns and
types before and after, and a contract that changes one is held on every push
and never sent. `TestEveryShippedContractChangesNoColumnAndCommutes` runs the
same check over every shipped contract, so CI fails one before it ships.
Express a NOT NULL as a `CHECK (col IS NOT NULL)` constraint.

The store writes the **minimum writer schema** (`meta.min_writer_schema`): the
highest expand any contract it holds declares. A lit whose registry stops
below it refuses to write to the store, naming `lit upgrade`; it still reads
the store (`operability`, `internal/store/schema_operability.go`). No
migration's SQL writes the row: a step that changes it fails, naming it.

Only a lit that reads the row is held to it. A lit built before the row
existed writes regardless, whatever its registry: every release through
v0.20.1 (schema 9), and builds of the schema 10 and 11 registries made before
it.

## A migration that changes what a stored value means

Nothing gates reads by version. A lit refuses to read a store only when a
table or column of the shape it reads is missing (`operability`,
`internal/store/schema_operability.go`), and otherwise reads every row as its
own code understands it. So a migration after which a released lit would
misread a value, rather than merely not know a new column, renames or drops
the baseline column that value lives in: v13 renames `issues.status` to
`status_name`, because a released lit would read a ticket in `review` as open
and startable. Every released lit then refuses the store and names
`lit upgrade`. That breaks every released reader at once, so the ticket and the
PR state it as a deliberate break.

## Released migrations are Up-frozen

goose keys migrations by version **number**, not by content: a workspace that has
applied version *N* is stamped on *N* and will never re-run it. So if version *N*'s
file is later refilled with different content, that content silently never reaches
already-stamped workspaces — missing columns, absent tables. This is exactly how the
migrate-drift epic (`links-migrate-drift-hh1t`) bricked workspaces: a baseline rewrite
refilled version slots 2 and 3 with new content while old workspaces stayed stamped on
the deleted content.

Two gates make a version number's content immutable from release forward. For v2+ that content is
the Up section only: goose never re-runs a stamped version's Up, but a Down always
runs from the binary doing the downgrade, so a released Down is fixed in place.

| Gate                                       | Lives in                                                  | What it proves                                                                                   |
| ------------------------------------------ | --------------------------------------------------------- | ------------------------------------------------------------------------------------------------ |
| `TestBaselineFileIsFrozen`                 | `internal/store/migrations/baseline_frozen_test.go`       | v1 (`00001_baseline.sql`) bytes never change — pinned to one sha256.                              |
| `TestReleasedMigrationsAreContentPinned`   | `internal/store/migrations/version_reuse_test.go`         | Every non-baseline released version's Up section and filename match `pinnedVersionContent`, and none is deleted, renamed, duplicated, or left unpinned. |

`[LAW:single-enforcer]` one content enforcer per version number: baseline_frozen owns
v1, the pin manifest owns v2+. To change a released migration's effect, **never edit
its Up or reuse its number** — add the change as the next free version number and pin
that. The gate's failure message says the same thing when it fires.

## The lossless contract

`design-docs/schema-reversibility.md` ("What rule 1 means, precisely") is the
authority. For every migration vN and every store S valid at vN:

- **Shape.** The schema after Down equals the schema a fresh Up to vN-1
  produces.
- **Round trip.** Up after Down gives back S, byte for byte on the export.
  Down after Up, from a store at vN-1, gives back that store.
- **Old code works.** The release binary for vN-1 reads, writes, and syncs the
  stepped-down store.

A Down that refuses, or that recreates a column with a default and documents
the loss, does not meet this.

### The stash carrier

Data the other version cannot represent goes in `schema_stash (table_name,
row_key, column_name, value)`, a table outside the versioned schema. No Down
drops it, and the gate's comparisons leave it out.

- A Down that drops or rewrites user data copies it into the stash first,
  replacing what that stash held.
- The Down's last statements record an image of each unit an entry writes
  onto (`<entry>#image`): the part of the store a write at the version below
  could change under it. A ticket's closure (status, closed_at) for a
  resolution, and its resolution too for a redirect. A ticket's parent edges,
  whole, for follow-ups and the unfiled epic's children. Every column a
  restored row overwrites, for the other rows. A row's presence for a column
  the version below does not have.
- The settle runs before each forward step's Up, with the store at the
  version the Down left. It deletes every entry whose unit no longer matches
  its image. The store below wrote that unit, so the Up derives it from that
  write. It lists what it dropped as `migration.stash_settled`.
- The replay writes the rest back, whole. It runs after each forward step,
  before the next step reads the store, because v7's Up reads the edges and
  lanes v6's replay returns. It deletes every entry and image it reads, so an
  entry whose row is gone does not stay pending.
- Entries no settle can judge are held, never written. These are a store an
  older release raised without replaying, or a stash a Down with no images
  wrote. They stay in the carrier until the next Down replaces them, and
  every write open lists them as `migration.stash_held`.

The table's one definition is `stash_carrier.ddl`, embedded as
`migrations.StashCarrierDDL`. Every stash a Down writes runs it first, so the
first Down that stashes creates the table. A replay never creates it: a store
without the carrier holds nothing to replay. A test
fails on any registry migration that defines `schema_stash` other than by that
copy, or alters or drops it.

### One source for the stash SQL

`stash.go` holds both halves:

- `Restores` declares each version's stash: a `Column`, a whole-table or
  sliced `Rows`, or a slice whose rows the replay makes exact again (`Prune`).
- Each stash generates its SQL. `StashSQL` is what the Down carries, and
  `TestEveryReleasedDownStashesWhatItsUpReplays` fails unless the Down holds
  it as generated, followed at the Down's end by every `ImageSQL`.
  `SettleSQL` is what `SettleStash` runs, and `RestoreSQL` is what
  `ReplayStash` runs.
- `SettleStash` is the one judge and `ReplayStash` the one restorer. The
  runner's forward step (`upByOne`) calls both, and so does the round-trip
  gate.

The replay lives outside the Up, so a released Down is made lossless without
touching its pinned Up. A released lit raises a store with the same Up bytes
and never settles or replays, so the entries it leaves are held
(`heldStash`).

The carrier holds string columns (`VARCHAR`, `TEXT`) and `INT` columns read
back as text. That covers every column a released Down stashes. The design
asks for the canonical export's encoding, but that encoder is Go and a goose
step is SQL, so the step encodes in SQL and the round-trip gate proves the
result against the export.

- A one-column key is that column's text. A composite key joins its parts with
  `CHAR(31)`. Dolt's JSON formatting never enters a key.
- An entry's `column_name` carries the slice's tag (`*unfiled`,
  `lane@unfiled`). Two versions that stash the same table or column then never
  replay or overwrite each other's entries.
- `SUBSTRING(<c>, 1)` is load-bearing. Dolt's `JSON_ARRAY` over a `TEXT`
  column encodes the column's storage address instead of its text.
- The column restore is a single-table `UPDATE`. Dolt refuses
  `UPDATE issues JOIN schema_stash` with `issues_status_check` on a valid row.

### Exemptions

`releasedDestructiveUp` in `migration_round_trip_test.go` lists the released
Ups that destroyed data on every store they ran on (v4, v7, v10). No Down can
return what is already gone, so the check from the version below skips them.
The list is permanent and closed. An exempt version that passes fails the
gate, and a new migration is never added to it.

## Why this lives at the registry, not at the call site

`[LAW:one-source-of-truth]`: the migration file is the single source for
both directions. There is no parallel "down scripts" directory, no helper
package keeping a map of file → inverse; both Up and Down live in the same
file that goose reads. The gate checks the same bytes goose reads, so the
"is this migration invertible" claim cannot drift from the bytes that make
the claim true.

`[LAW:types-are-the-program]`: "this migration is invertible" is encoded by
the presence of an exercised `+goose Down` section. The CI gates are the
type-checker. A migration that fails either gate is a migration the
downgrade pipeline cannot use — and the build fails, not Open, not
production.

`[LAW:no-defensive-null-guards]`: the gates are positive ("has Down" /
"Down round-trips"), not negative ("guards against missing Down at runtime").
A missing Down is a build-time failure, not a runtime defense.

## The baseline's Down

`00001_baseline.sql` ships a Down section that drops every baseline table.
This is **destructive** — running it leaves a workspace with no schema and
no data. The downgrade pipeline (`Downgrade()`) refuses this case by default
*before* invoking goose, so the destructive Down is unreachable from the
user-facing `lit downgrade` command. The Down section exists in the file
because:

1. The static gate requires it, and the round-trip gate checks it removes
   every baseline table.
2. Future tooling (e.g. test fixtures, schema-reset helpers) may want to
   exercise the down-to-zero path explicitly.

The refusal of "downgrade past baseline" is `Downgrade()`'s responsibility,
not the baseline file's. See `internal/store/downgrade.go` (the
`DowngradeBelowBaselineError` path) for the refusal shape — it fires before
goose is invoked, so the baseline's destructive Down is unreachable from
the user-facing `lit downgrade` command.
