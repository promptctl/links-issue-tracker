package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/promptctl/links-issue-tracker/internal/engine"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/release"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/version"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// UpgradeTargetBehindError reports that the requested upgrade target's schema
// support ends BELOW the workspace's current applied schema — installing it
// would leave a binary that cannot even open this workspace. Upgrade refuses
// rather than stranding the user; the remedy is whichever traversal can run
// from here, and that is decided by whether the RUNNING binary's schema support
// (Running) covers every version from Target up to Current — the span a reverse
// crosses, one down-migration per version:
//
//   - covered: this binary carries every migration between the target and the
//     workspace, so this is a plain backward move — `lit downgrade` CAN run (it
//     reverses the schema, then installs the older binary). Point at it.
//   - not covered: either the workspace was migrated by a newer lit, whose
//     down-migrations live only in that lit (whether or not this binary can
//     open the workspace — an ahead goose log over an intact baseline opens
//     fine), or the target sits below this binary's baseline, which no reverse
//     here reaches. The remedy is a NEWER target, never a reverse.
//
// [LAW:types-are-the-program] The remedy is derived from the schema versions
// it depends on, not from a proxy such as whether the open succeeded —
// an open that succeeds does not mean this binary holds the down-migrations.
// It is the mirror of store.DowngradeTargetAheadError: each direction refuses
// the other's job, so version traversal has exactly two entry points and
// neither impersonates the other [LAW:one-type-per-behavior].
type UpgradeTargetBehindError struct {
	Current int64
	Target  int64
	Tag     release.Tag
	// Running is the running binary's schema support (version.Info.Schema):
	// the migrations it carries, and so the only ones it can reverse.
	Running version.SchemaSupport
}

func (e *UpgradeTargetBehindError) Error() string {
	// [LAW:dataflow-not-control-flow] the schema versions select the remediation
	// text; the refusal itself (target below workspace) is the same fact either way.
	if e.Running.Covers(e.Target, e.Current) {
		return fmt.Sprintf(
			"cannot upgrade to %s: its schema support ends at v%d but this workspace is already at v%d — that is a backward move; use `lit downgrade --to %s` instead (it reverses the schema before installing the older binary)",
			e.Tag, e.Target, e.Current, e.Tag,
		)
	}
	return fmt.Sprintf(
		"cannot upgrade to %s: it supports only through schema v%d but this workspace is at v%d — pick an upgrade target whose schema support reaches v%d or newer (this binary's schema support, v%d–v%d, does not cover v%d–v%d, so it cannot reverse the schema to this target)",
		e.Tag, e.Target, e.Current, e.Current, e.Running.Min, e.Running.Max, e.Target, e.Current,
	)
}

// RefusesCommand: the same --to is refused on every run. [LAW:single-enforcer]
func (*UpgradeTargetBehindError) RefusesCommand() {}

var _ model.Refusal = (*UpgradeTargetBehindError)(nil)

// upgradeLeaf composes the release pipeline (internal/release) into the
// forward-direction counterpart of `lit downgrade`. Where downgrade must reverse
// the schema itself before installing the older binary — because only the
// current, newer binary holds those down-migrations — upgrade does NOT touch the
// schema: the migrations to move FORWARD live in the TARGET binary's registry,
// not this one's, so the forward migration happens on the installed binary's
// next Open() through the existing migrate() boundary (snapshot-first, quarantine,
// atomic). Upgrade's job is therefore purely resolve + install.
//
// [LAW:one-type-per-behavior] downgrade and upgrade are one behavior — version
// traversal parameterized by direction — sharing the single release seam
// (Resolver + Installer + currentBinaryPath). The schema step is owned by
// whichever binary has the migrations; that is the ONLY thing the direction
// changes, and it is why upgrade has no store schema call while downgrade does.
// [LAW:no-mode-explosion] One flag (--to), whose default value is the latest
// published release (resolved through the release feed) — a default, not a
// second mode; every stage below runs identically either way. No
// --dry-run/--force; each must earn its way via a concrete user need.
// Downgrade keeps requiring --to: a backward move stays deliberate, so
// "latest" can never be a downgrade target.
//
// It is a WORKSPACE-mode command, not an app-mode one: upgrade must run in the
// exact state it is FOR — a workspace whose schema is ahead of this binary, on
// which a normal store open refuses with UnsupportedSchemaVersionError. So it
// resolves only the workspace paths here and opens the store best-effort inside
// workspaceSchemaReader, rather than letting the app pre-open (and dead-end) the
// store before this code runs. It also never writes the store — the only write
// is to the binary on disk — so read-only best-effort access is exactly right.
func upgradeLeaf() wsLeaf {
	return withWorkspaceSchema(func() upgradeDeclaration {
		return upgradeLeafWith(&release.HTTPResolver{}, &release.HTTPInstaller{}, currentBinaryPath)
	})()
}

// upgradeForm is which of `lit upgrade`'s two forms the flags asked for: the
// install of a release (bare, or `--to`), or `--remote`, the lift of a
// remote's schema hold, which installs nothing. [LAW:types-are-the-program]
// a closed enum the parse produces once.
type upgradeForm int

const (
	upgradeInstall upgradeForm = iota
	upgradeLiftRemote
)

// upgradeFormOf reads the parsed flag set as one form; `--remote` beside
// `--to` is refused here, the one place the combination rule lives.
// [LAW:single-enforcer]
func upgradeFormOf(fs *cobraFlagSet) (upgradeForm, error) {
	to, remote := fs.Changed("to"), fs.Changed("remote")
	switch {
	case remote && !to:
		return upgradeLiftRemote, nil
	case !remote:
		return upgradeInstall, nil
	}
	return 0, model.ValidationError{Message: "upgrade: --remote lifts a remote's schema hold and installs nothing; give it without --to"}
}

// upgradeDeclaration is `lit upgrade` declared: its one flag set, carried by
// the install form's leaf, and the lift form's remote read from that same
// parse.
type upgradeDeclaration struct {
	leaf   upgradeLeafShape
	remote func() (string, error)
}

// schemaHoldLifter is the schema-side dependency the lift form calls. The
// production implementation is the engine's storage.SchemaMigrator; tests
// substitute a fake.
type schemaHoldLifter interface {
	LiftSchemaHold(ctx context.Context) (storage.SchemaHoldLifted, error)
}

// liftScope is what the lift form's work runs against: the lift, and the push
// of the lifted head, which closes over the sync session the form opened.
type liftScope struct {
	holder schemaHoldLifter
	push   func(ctx context.Context, inv Invocation) error
}

// liftRemoteHoldWork lifts this backlog's schema hold and pushes the lifted
// head. The push sends a head at the hold's schema, which is the remote's, so
// it is no raise; the remote rises when a migrating open brings this backlog
// forward and a release's `lit sync push` sends it. A backlog with no hold
// lifts nothing and still pushes: a lift whose push failed is run again and
// pushes the lift it already committed.
func liftRemoteHoldWork(ctx context.Context, inv Invocation, remote string, scope liftScope) error {
	telemetry.Set(ctx, "upgrade.remote", remote)
	lifted, err := scope.holder.LiftSchemaHold(ctx)
	if err != nil {
		return err
	}
	facts, counts := lifted.EventRecord()
	telemetry.Record(ctx, facts, counts)
	if _, err := fmt.Fprintf(inv.Stdout, "%s; pushing to %s\n%s\n", liftedLine(lifted), remote, liftRiseLine); err != nil {
		return err
	}
	return scope.push(ctx, inv)
}

// liftRiseLine is how a lifted remote rises: in two pushes, the lift's and a
// release's, because a lifting push that also raised would be refused as a
// raise past the hold the remote still carries.
const liftRiseLine = "the remote rises when a lit at a higher schema opens this backlog and a release's `lit sync push` sends it."

// liftedLine is the lift's result as a sentence: the hold it removed, or that
// there was none.
func liftedLine(lifted storage.SchemaHoldLifted) string {
	var parts []string
	if lifted.Lifted != 0 {
		parts = append(parts, fmt.Sprintf("lifted this backlog's schema hold at v%d", lifted.Lifted))
	}
	if lifted.ContractHoldLifted != 0 {
		parts = append(parts, fmt.Sprintf("lifted its contract hold at v%d, so the contracts above it gate again", lifted.ContractHoldLifted))
	}
	for _, malformed := range lifted.Malformed {
		parts = append(parts, fmt.Sprintf("lifted a hold no push could read (%s)", malformed))
	}
	if len(parts) == 0 {
		return "this backlog holds no schema hold"
	}
	return strings.Join(parts, "; ")
}

// upgradeScope is what an upgrade leaf's work runs against: the target
// workspace's schema reader and this binary's own version info — the two facts
// the backward-move refusal and the already-current no-op compare.
// [LAW:types-are-the-program] the pair travels together, so no consumer can
// hold one without the other.
type upgradeScope struct {
	schema  schemaReader
	current version.Info
}

// upgradeLeafShape is upgrade's leaf over exactly those two facts rather than
// over a resolved workspace, which is what lets a test drive the real
// declaration→parse→work path against fakes with no Dolt workspace anywhere.
type upgradeLeafShape = leaf[upgradeScope]

// withWorkspaceSchema adapts an upgrade leaf to the workspace pipeline, binding
// the best-effort schema reader for the resolved workspace to this binary's
// version info. [LAW:no-ambient-temporal-coupling] Only the WORK is wrapped, so
// the declaration — and therefore `lit upgrade --help` — precedes both.
func withWorkspaceSchema(declare func() upgradeDeclaration) wsLeafFn {
	return func() wsLeaf {
		d := declare()
		return adaptLeaf[upgradeScope, workspace.Info](d.leaf, func(ctx context.Context, inv Invocation, ws workspace.Info, positional []string) error {
			form, err := upgradeFormOf(d.leaf.fs)
			if err != nil {
				return err
			}
			if form == upgradeLiftRemote {
				// The sync open never migrates, which is what lets this binary
				// open a backlog held below its registry — the state a lift is
				// for — where the migrating open would refuse it.
				remote, err := d.remote()
				if err != nil {
					return err
				}
				command := []string{"upgrade"}
				return runWithSyncSession(ctx, inv, ws, func(ctx context.Context, session syncSession) error {
					migrator, err := storage.SchemaMigration.Of(session.engine)
					if err != nil {
						return err
					}
					// The remote is resolved before the hold is lifted, so a
					// remote the push would skip leaves the store held.
					target, err := requireLivePushTarget(ctx, inv, ws, session, remote, command)
					if err != nil {
						return err
					}
					remote = target.remote.String()
					return liftRemoteHoldWork(ctx, inv, remote, liftScope{holder: migrator, push: func(ctx context.Context, inv Invocation) error {
						return pushLiveStore(ctx, inv, ws, session, remote, livePushOptions{command: command})
					}})
				})
			}
			current, err := version.Get()
			if err != nil {
				return fmt.Errorf("upgrade: read this binary's version info: %w", err)
			}
			return d.leaf.work(ctx, inv, upgradeScope{schema: workspaceSchemaReader{ws: ws, env: inv.Env}, current: current}, positional)
		})
	}
}

// upgradeResolver is upgrade's release-side dependency: tag→Target resolution
// plus the latest-tag lookup that serves as --to's default value. Downgrade
// depends on release.Resolver alone — it has no latest, by design.
type upgradeResolver interface {
	release.Resolver
	release.LatestResolver
}

// schemaReader is the schema-side dependency upgrade's work reads to make the
// symmetric backward-move refusal. The production implementation is
// workspaceSchemaReader; tests substitute a fake.
//
// [LAW:types-are-the-program] Upgrade needs exactly the workspace's applied
// schema version — so it depends on that one verb, not on a whole opened store.
// This keeps the pipeline testable without a real Dolt workspace.
type schemaReader interface {
	AppliedSchemaVersion(ctx context.Context, stderr io.Writer) (int64, error)
}

// workspaceSchemaReader reads the workspace schema by opening the store
// best-effort. It tolerates the ONE open failure upgrade exists to fix — a
// workspace whose schema is ahead of this binary — because that refusal
// (UnsupportedSchemaVersionError) is the very message that sent the user here and
// it carries the workspace version as data. Reading the version off the refusal
// is what stops `lit upgrade` from dead-ending on the store it cannot open. Any
// OTHER open failure propagates.
// [LAW:no-silent-failure]
// [LAW:dataflow-not-control-flow] the applied version is handshake DATA taken
// from a clean open's value OR the typed refusal — never inferred from a query
// happening to succeed.
type workspaceSchemaReader struct {
	ws  workspace.Info
	env environ.Env
}

func (r workspaceSchemaReader) AppliedSchemaVersion(ctx context.Context, stderr io.Writer) (applied int64, err error) {
	st, err := engine.Open(ctx, r.env, stderr, engine.ReadOnly, r.ws.DatabasePath, r.ws.WorkspaceID)
	if err != nil {
		if v, ok := appliedVersionFromOpenErr(err); ok {
			return v, nil
		}
		return 0, err
	}
	// [LAW:no-silent-failure] Store.Close releases the workspace shared lock; a
	// discarded close error could leave the workspace pinned against a later
	// snapshot restore. Surface it into the return, but never let it mask a real
	// read error — the primary failure wins, close only fills a clean return.
	defer func() {
		if cerr := st.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	reportOpenMigration(ctx, stderr, storage.OpenMigration(st))
	migrator, err := storage.SchemaMigration.Of(st)
	if err != nil {
		return 0, err
	}
	return migrator.AppliedSchemaVersion(ctx)
}

// appliedVersionFromOpenErr recovers the workspace's applied schema version from
// a store-open failure when — and only when — that failure is the schema-ahead
// refusal. UnsupportedSchemaVersionError.WorkspaceVersion IS the applied version,
// stated by the binary that could not operate it, so upgrade reads it and moves
// on. handled=false means the error is something else entirely (a genuine open
// failure the caller must surface). [LAW:types-are-the-program] the typed refusal
// carries the datum; there is no string parsing of the message.
func appliedVersionFromOpenErr(err error) (version int64, handled bool) {
	var ahead *store.UnsupportedSchemaVersionError
	if errors.As(err, &ahead) {
		return ahead.WorkspaceVersion, true
	}
	return 0, false
}

// runUpgradeWith is the body parameterised over the typed dependencies so tests
// can substitute fakes. The exported runUpgrade picks the production
// implementations: workspaceSchemaReader for the best-effort schema read,
// version.Get for this binary's identity, HTTPResolver/HTTPInstaller for the
// release side, and currentBinaryPath for binary-path resolution.
//
// Sequence (each stage runs unconditionally; failure stops the pipeline):
//  1. Resolve the target tag: the normalized --to value, or — when --to is
//     omitted — the latest published release, from the release feed.
//  2. Resolve the tag through the release manifest → typed Target.
//  3. Read the workspace schema; refuse a target whose schema support ends below
//     it (a backward move — UpgradeTargetBehindError names the right remedy from
//     whether this binary's schema support covers the span from the target up
//     to the workspace: a reverse, or a newer target).
//  4. An unpinned invocation that is already on the resolved release keeps it:
//     a friendly no-op naming the version. A pinned --to always installs — the
//     explicit tag is a command (and the reinstall path for a damaged binary).
//  5. Resolve the running binary's real path and atomically install the target.
//  6. Print from → to. The next lit invocation runs the installed binary, whose
//     Open() forward-migrates the workspace if it trails the new registry.
//
// [LAW:dataflow-not-control-flow] The pipeline runs the same stages every
// invocation; the tag, its origin (pinned or defaulted), and the
// applied/target versions are data, not mode toggles.
func upgradeLeafWith(
	resolver upgradeResolver,
	installer release.Installer,
	binPathFn func() (string, error),
) upgradeDeclaration {
	fs := newCobraFlagSet("upgrade")
	to := fs.String("to", "", "Target binary version (release tag vX.Y.Z, e.g. v0.9.0); omit to upgrade to the latest release")
	remote := fs.String("remote", "", "Lift the schema hold a remote downgrade set on this remote, and install nothing")
	const usageLine = "usage: lit upgrade [--to <version>] | lit upgrade --remote <name>"
	return upgradeDeclaration{remote: func() (string, error) { return requireRemoteFlag("upgrade", *remote) }, leaf: upgradeLeafShape{fs: fs, usage: usageLine, positionals: 0, work: func(ctx context.Context, inv Invocation, scope upgradeScope, _ []string) error {
		// [LAW:parse-dont-validate] --to's default value is the latest published
		// release. The flag set carries omitted-vs-given as typed data (Changed),
		// so only a truly omitted flag selects the feed as the tag's source — an
		// explicitly empty --to (a broken shell expansion, say) still fails
		// normalizeReleaseTag's validation loudly rather than silently installing
		// an unrequested "latest". pinned also decides whether already-current is
		// a no-op or a reinstall.
		pinned := fs.Changed("to")
		var tag release.Tag
		var err error
		if pinned {
			tag, err = normalizeReleaseTag(*to, "upgrade")
		} else {
			tag, err = resolver.LatestTag(ctx)
		}
		if err != nil {
			return err
		}
		// [LAW:nothing-unseen] the release the command resolved — the one it
		// installs, keeps the binary past, or refuses — and the schema versions
		// the refusal and its remedy are decided from, each set as soon as it is
		// known so an exit before the decision still carries them.
		telemetry.Set(ctx, "upgrade.tag", tag.String())

		platform := release.CurrentPlatform()
		target, err := resolver.Resolve(ctx, tag, platform)
		if err != nil {
			return err
		}
		telemetry.Set(ctx, "upgrade.target_schema_max", target.Manifest.Schema.Max)
		telemetry.Set(ctx, "upgrade.running_schema_min", scope.current.Schema.Min)
		telemetry.Set(ctx, "upgrade.running_schema_max", scope.current.Schema.Max)

		// [LAW:no-silent-failure] Read the workspace schema BEFORE installing so a
		// backward-move request is refused without having overwritten the binary.
		// A target whose schema support ends below the workspace could not open it,
		// so installing it would strand the user; the refusal names the right remedy
		// (downgrade vs. a newer target) from whether this binary's schema support
		// covers the span from the target up to the workspace.
		applied, err := scope.schema.AppliedSchemaVersion(ctx, inv.Stderr)
		if err != nil {
			return fmt.Errorf("upgrade: read workspace schema version: %w", err)
		}
		telemetry.Set(ctx, "upgrade.workspace_schema", applied)
		if target.Manifest.Schema.Max < applied {
			return &UpgradeTargetBehindError{
				Current: applied,
				Target:  target.Manifest.Schema.Max,
				Tag:     tag,
				Running: scope.current.Schema,
			}
		}

		// An unpinned invocation asked for "current"; a binary at or ahead of the
		// resolved latest already satisfies it. Ordering, not equality: the feed
		// names the most recently CREATED release, so a backport tag for an older
		// line can be "latest" while the installed binary is newer — moving
		// backward stays a deliberate act (--to, or lit downgrade), never the
		// default path's doing. A pinned --to falls through and installs — the
		// explicit tag is a command, and the reinstall path for a damaged binary.
		// A dev build always proceeds: IsDev is the typed fact, so the guarantee
		// does not rest on version-string comparisons. A release.Tag is always
		// vX.Y.Z, so it orders against the running version. This check runs
		// AFTER the backward-move refusal: a workspace ahead of even the latest
		// release must be refused loudly (naming both schema ranges), never
		// soothed with "already current".
		alreadyCurrent := !pinned && !scope.current.IsDev && semver.Compare("v"+scope.current.Version, tag.String()) >= 0
		// [LAW:nothing-unseen] keeping the binary and installing one both exit 0.
		telemetry.Set(ctx, "upgrade.already_current", alreadyCurrent)
		if alreadyCurrent {
			_, err = fmt.Fprintf(inv.Stdout,
				"already current: keeping v%s (latest published release is %s); nothing to install.\n",
				scope.current.Version, tag,
			)
			return err
		}

		binPath, err := binPathFn()
		if err != nil {
			return fmt.Errorf("upgrade: resolve current binary: %w", err)
		}

		if err := installer.Install(ctx, target, binPath); err != nil {
			// [LAW:no-silent-failure] Nothing about the workspace schema has changed
			// yet (upgrade never touches it), so recovery is simply "install the
			// target yourself, or stay on this binary."
			return fmt.Errorf(
				"upgrade: installing %s failed: %w\n\nrecover by installing %s manually (download from %s), then re-running lit",
				tag, err, tag, target.Artifact.URL,
			)
		}
		telemetry.Set(ctx, "upgrade.installed_path", binPath)

		// [LAW:dataflow-not-control-flow] One print, every invocation. The forward
		// migration (if the workspace trails the new registry) is the installed
		// binary's job on its next Open — this command does not and cannot run it.
		_, err = fmt.Fprintf(inv.Stdout,
			"upgraded %s → %s (schema support through v%d) installed at %s\nthe next lit run migrates this workspace forward if it trails; re-run `lit version` to confirm.\n",
			fromLabel(scope.current), tag, target.Manifest.Schema.Max, binPath,
		)
		return err
	}}}
}

// fromLabel renders the running binary's identity for the from → to line: the
// v-prefixed release version, or a dev-build marker when nothing was stamped
// at link time (Info.IsDev is the typed form of that fact — no re-derivation
// from an empty string here).
func fromLabel(current version.Info) string {
	if current.IsDev {
		return "dev build"
	}
	return "v" + current.Version
}
