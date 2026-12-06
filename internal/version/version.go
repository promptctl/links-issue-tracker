// Package version is the single source of truth for "what binary am I and
// what can I do." It exposes a typed Info value carrying the binary's identity
// (link-time-injected version/commit/build-date/origin) plus its capability
// bounds (the schema-version range it can produce, derived from the embedded
// migration registry). Downstream code — the `lit version` command, the
// release manifest (internal/release), the `lit downgrade` resolver, and the
// refusal-message upgrade — all read this Info; nothing reconstructs it from
// parsed strings or duplicates its fields.
//
// [LAW:one-source-of-truth] One typed Info per binary; the schema fields are
// derived from internal/store/migrations at call time, not stored as separate
// constants that could drift.
// [LAW:single-enforcer] Only the package-level variables below are written at
// link time. No other code mutates them.
package version

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
	"golang.org/x/mod/semver"
)

// Build-time identity, stamped at link time via
// `-ldflags "-X .../internal/version.<field>=..."`. An unstamped field falls to
// the cautious reading: no Version is Info.IsDev, no Origin is Info.FromSource.
//
// [LAW:single-enforcer] Which producer stamps which field is checked against the
// producers themselves, in stamp_sites_test.go, not recited here — a recital
// here goes stale the first time a field is added.
// TestEveryProducerStampsOrigin owns Origin; TestOnlyTheJustfileOmitsVersion
// owns the deliberate omission that keeps a plain `just build` on IsDev==true.
// See BuildAge for why Commit/Date alone are worth stamping.
var (
	Version string
	Commit  string
	Date    string
	// Origin names the producer that built this binary. It is stamped rather
	// than inferred because inference provably does not work here: goreleaser
	// stamps Version from the tag ("0.14.0") and install.sh's source mode
	// stamps it from `git describe`, which on a tagged commit emits that exact
	// same string. No parse of Version can separate the two, and a parse that
	// tried would be a loose matcher over an exactly-produced value — so
	// provenance is carried as its own fact, never guessed from another one.
	// [LAW:types-are-the-program]
	Origin string
	// ReleasedSchema is the highest schema version a published release of lit
	// carries, as the producer of this binary knew it: the ceiling this binary
	// may move an existing workspace's schema to, and the highest schema a
	// commit it pushes may be at. See ReadReleasedSchemaCeiling for its grammar.
	ReleasedSchema string
	// ReleaseHistory is every release of lit the producer of this binary
	// knew, from its release tags (tools/release-history): comma-separated
	// `<version>:<date>:<schema>` entries, oldest first. Empty when the
	// producer read no tags. See ReadReleaseHistory.
	ReleaseHistory string
)

// ReleasedSchemaCarried is goreleaser's stamp for ReleasedSchema on a real
// release: every migration a release binary carries is released, because the
// binary is the release.
const ReleasedSchemaCarried = "carried"

// The labels a ReleasedSchema stamp of the form "<version>@<label>" may carry
// besides a release tag's name: goreleaser's snapshot build, and a from-source
// build of a checkout with no release tag.
const (
	releasedLabelSnapshot = "snapshot"
	releasedLabelNoTag    = "none"
)

// SchemaCeiling is the highest schema version a raise may put in place, and
// where that bound came from, in words a refusal or `lit version` can print
// as they are. Two producers make one: the released-schema ceiling this
// binary's build stamp carries (ReadReleasedSchemaCeiling), and a store's
// schema hold (internal/store, meta.schema_hold). A raise is bound by the
// lower of the two, which Lower picks. [LAW:one-type-per-behavior] a bound
// with a reason is one type however it was produced.
type SchemaCeiling struct {
	Max    int64
	Source string
	// Bound is which bound this is, so a reader acts on the kind and never
	// parses Source: a refusal's remedy differs by what set the ceiling.
	// [LAW:types-are-the-program]
	Bound SchemaBound
}

// SchemaBound is what set a SchemaCeiling: the bound's producer, named as a
// value so every reader selects on it, never on the Source prose.
type SchemaBound string

const (
	// BoundReleased is the released-schema ceiling the build stamp carries;
	// only a published release has one reaching a newer schema.
	BoundReleased SchemaBound = "released"
	// BoundHold is a store's schema hold, meta.schema_hold, which a remote
	// downgrade set and only `lit upgrade --remote` lifts.
	BoundHold SchemaBound = "hold"
	// BoundCarried is this lit's own schema: the ceiling a store created
	// empty is made at, which no raise exceeds.
	BoundCarried SchemaBound = "carried"
	// BoundContract is the version below a contract a remote has not taken:
	// a contract reaches a remote below it only through its gate
	// (internal/store, schema_contract.go), so no other push sends it a commit
	// at or above that contract. A push that creates a remote is not bound by
	// it: a remote with no history has no writer a contract could lock out.
	BoundContract SchemaBound = "contract"
	// BoundNone is the unbounded ceiling, Lower's identity.
	BoundNone SchemaBound = "none"
)

// Lower is the lower of c and other: other when its Max is at or below c's,
// c otherwise. A tie takes other: every site lowers this lit's own bound by a
// store's hold, and at a tie the hold is the bound whose remedy clears both,
// since a release the released ceiling's remedy installs is refused by the
// equal hold again.
func (c SchemaCeiling) Lower(other SchemaCeiling) SchemaCeiling {
	if other.Max <= c.Max {
		return other
	}
	return c
}

// UnboundedSchemaCeiling is the ceiling no schema exceeds: Lower's identity,
// the value a store with no schema hold yields so every site lowers by the
// hold unconditionally. [LAW:dataflow-not-control-flow] The zero value is not
// used for "no hold": a ceiling of 0 would hold every store.
func UnboundedSchemaCeiling() SchemaCeiling {
	return SchemaCeiling{Max: math.MaxInt64, Source: "no schema hold", Bound: BoundNone}
}

// ReadReleasedSchemaCeiling reads the ReleasedSchema stamp:
//
//   - "" (a bare `go build`, `go run`): ceiling 0. Nothing says which of its
//     migrations a release carries, so it raises no existing workspace's
//     schema and pushes no commit with a schema. Unknown fails closed.
//   - "carried" (a release): the schema this binary embeds.
//   - "<version>@<label>": that version, read by the producer from the release
//     tag the label names, or "none" for a checkout with no release tag, or
//     "snapshot" for goreleaser's snapshot build.
//
// Any other stamp is a broken producer, reported rather than read as some
// ceiling. [LAW:no-silent-failure] [LAW:parse-dont-validate]
//
// cmd/lit reads this once and hands it down on the run's environ.Env; no code
// below the composition root reads the stamp, so tests construct stores with
// whatever ceiling they are about.
func ReadReleasedSchemaCeiling() (SchemaCeiling, error) {
	switch ReleasedSchema {
	case "":
		return SchemaCeiling{Source: "this lit was built without a released-schema stamp", Bound: BoundReleased}, nil
	case ReleasedSchemaCarried:
		support, err := CarriedSchemaSupport()
		if err != nil {
			return SchemaCeiling{}, err
		}
		return SchemaCeiling{Max: support.Max, Source: "this lit is a release, and carries only released migrations", Bound: BoundReleased}, nil
	}
	digits, label, ok := strings.Cut(ReleasedSchema, "@")
	n, err := strconv.ParseInt(digits, 10, 64)
	if !ok || label == "" || err != nil || n < 0 {
		return SchemaCeiling{}, fmt.Errorf("this lit was built with released-schema stamp %q, which is neither %q nor <schema version>@<label>", ReleasedSchema, ReleasedSchemaCarried)
	}
	switch label {
	case releasedLabelSnapshot:
		return SchemaCeiling{Max: n, Source: "this lit is a snapshot build, which no release vouches for", Bound: BoundReleased}, nil
	case releasedLabelNoTag:
		return SchemaCeiling{Max: n, Source: "the checkout this lit was built from had no release tag", Bound: BoundReleased}, nil
	}
	return SchemaCeiling{Max: n, Source: "stamped at build time from release tag " + label + " in the checkout this lit was built from", Bound: BoundReleased}, nil
}

// releaseTagPattern is scripts/release-tags.sh's RELEASE_TAG_ERE: a release
// tag is exactly vMAJOR.MINOR.PATCH with no leading zero in any part, the
// shape release-validate.yml cuts, so every release tag is valid semver.
//
// [LAW:one-source-of-truth] exception: release-tags.sh is the definition; Go
// cannot source it, so this is its one Go copy (internal/release.ParseTag and
// the release history read it), and TestReleaseTagParsesExactlyTheReleaseTags
// (scripts/install_test.go) holds the copy to the same accept-set.
var releaseTagPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// IsReleaseTag reports whether s is a release tag, vX.Y.Z exactly.
func IsReleaseTag(s string) bool { return releaseTagPattern.MatchString(s) }

// Release is one published release of lit: its version (the release tag
// without its v), the UTC day it was tagged, and the highest schema its
// registry carries.
type Release struct {
	Version string
	Date    time.Time
	Schema  int64
}

// History is a release history: release versions, each once, oldest first.
// [LAW:parse-dont-validate] ParseReleaseHistory is the only way to make a
// non-empty one, so holding a History is the proof of its order, and the
// zero History is no release at all.
type History struct {
	releases []Release
}

// Releases is the history's releases, oldest first.
func (h History) Releases() []Release { return slices.Clone(h.releases) }

// String is the history as its stamp: FormatReleaseHistory's grammar.
func (h History) String() string { return FormatReleaseHistory(h.releases) }

// ReadReleaseHistory reads the ReleaseHistory stamp (ParseReleaseHistory).
// cmd/lit reads it once and hands it down on the run's facts.
func ReadReleaseHistory() (History, error) {
	return ParseReleaseHistory(ReleaseHistory)
}

// ParseReleaseHistory reads a release history stamp: no releases when it is
// empty (a bare `go build`, or a checkout with no release tag), so nothing
// decided on release history passes. Any other stamp that is not
// `<version>:<YYYY-MM-DD>:<schema>` entries, each a release version
// (IsReleaseTag) listed once, oldest first, is a broken producer, reported
// rather than read as some history. [LAW:parse-dont-validate]
// [LAW:no-silent-failure]
func ParseReleaseHistory(stamp string) (History, error) {
	if stamp == "" {
		return History{}, nil
	}
	var releases []Release
	for _, entry := range strings.Split(stamp, ",") {
		parts := strings.Split(entry, ":")
		if len(parts) != 3 {
			return History{}, fmt.Errorf("this lit was built with release history entry %q, which is not <version>:<YYYY-MM-DD>:<schema>", entry)
		}
		date, dateErr := time.Parse(time.DateOnly, parts[1])
		schema, schemaErr := strconv.ParseInt(parts[2], 10, 64)
		if parts[0] == "" || dateErr != nil || schemaErr != nil || schema < 1 {
			return History{}, fmt.Errorf("this lit was built with release history entry %q, which is not <version>:<YYYY-MM-DD>:<schema>", entry)
		}
		release := Release{Version: parts[0], Date: date, Schema: schema}
		if !IsReleaseTag("v" + release.Version) {
			return History{}, fmt.Errorf("this lit was built with release history entry %q, whose version is not a release version (X.Y.Z)", entry)
		}
		if n := len(releases); n > 0 && semver.Compare("v"+releases[n-1].Version, "v"+release.Version) >= 0 {
			return History{}, fmt.Errorf("this lit was built with release history %q, which does not list its releases once each, oldest first", stamp)
		}
		releases = append(releases, release)
	}
	return History{releases: releases}, nil
}

// FormatReleaseHistory is releases as the ReleaseHistory stamp, the grammar
// ParseReleaseHistory reads: `<version>:<YYYY-MM-DD>:<schema>` entries joined
// by commas. [LAW:one-source-of-truth] the stamp's one writer, beside its
// one reader.
func FormatReleaseHistory(releases []Release) string {
	entries := make([]string, len(releases))
	for i, r := range releases {
		entries[i] = fmt.Sprintf("%s:%s:%d", r.Version, r.Date.Format(time.DateOnly), r.Schema)
	}
	return strings.Join(entries, ",")
}

// OriginRelease is the only value meaning "this binary will not be refreshed
// by rebuilding a working tree". Every other value — including the empty
// string a bare `go build` or `go test` leaves — describes a binary built from
// a tree that can land changes without it, so the unstamped case reads as
// from-source: the direction that warns rather than the one that goes quiet.
// [LAW:no-silent-failure]
const OriginRelease = "release"

// OriginSource is what both from-source entrypoints stamp — the Justfile's
// `build` recipe and scripts/install.sh's source mode, via the shared
// LIT_BUILD_ORIGIN in scripts/version-ldflags.sh.
const OriginSource = "source"

// StaleBuildThreshold is the build age past which `lit version` flags a
// locally built binary as worth rebuilding. Build-age reporting exists
// because a stale local binary silently misses landed fixes, and without it
// nothing in `lit version` tells anyone the binary predates them.
// [LAW:one-source-of-truth] the one constant every staleness check compares
// against.
const StaleBuildThreshold = 7 * 24 * time.Hour

// Info is the typed snapshot of this binary's identity and capabilities. It is
// the single shape every downstream consumer reads; consumers MUST NOT parse
// `lit version` human output to reconstruct any field on this struct.
//
// [LAW:types-are-the-program] Every field is either link-time identity
// (Version/Commit/Date/Origin), registry-derived (Schema), or a question about
// that identity promoted to a field so consumers need not reimplement it —
// IsDev ("no Version stamped") and FromSource ("Origin is not release").
type Info struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
	IsDev   bool   `json:"is_dev"`
	// FromSource is true when this binary was built from a working tree that
	// can move on without it — the discriminator build-age staleness actually
	// turns on. Deliberately a second field beside IsDev rather than a reading
	// of it: `just install` stamps a `git describe` Version, so the binary
	// agents run has IsDev == false while being exactly the locally-built
	// binary whose age matters. "Was a Version stamped" (what `lit version`
	// and the upgrade resolver ask) and "can this binary be behind its own
	// tree" are different questions, and each gets its own field instead of
	// one field answering both wrongly.
	// [LAW:one-source-of-truth]
	//
	// Never serialized. Info's only JSON encoding is release.Manifest, and
	// this question is meaningless for a release: a published artifact is not
	// a working tree that can move on without it, so the answer is a constant
	// false carrying no information. Keeping it off the wire is not tidiness
	// but compatibility — `lit upgrade` is run BY the old binary to discover a
	// new release, so every manifest consumer is older than its producer, and
	// binaries already in the field decode manifests with
	// DisallowUnknownFields (release.HTTPResolver.Resolve does not). Emitting
	// `from_source` would make the next release's manifest undecodable to every
	// such lit, breaking the upgrade path at exactly the release that shipped
	// it — and the in-band remedy for a broken upgrade is the upgrade.
	// [LAW:types-are-the-program] the tag is what makes that unrepresentable,
	// rather than a rule mkmanifest must remember.
	FromSource bool          `json:"-"`
	Schema     SchemaSupport `json:"schema_support"`
}

// SchemaSupport is the inclusive schema-version range this binary can produce
// against a workspace. Min is the registry's baseline; Max is its highest
// migration. Both are derived from internal/store/migrations at call time.
//
// [LAW:one-source-of-truth] These bounds are the same numbers the migration
// runner uses to decide forward-compat; every holder of this binary's support
// gets it from CarriedSchemaSupport, never from a parallel construction.
// [LAW:single-enforcer] Covers is the one answer to whether a binary can
// reverse a span: `lit downgrade` refuses on it and `lit upgrade` picks its
// remedy on it.
type SchemaSupport struct {
	Min int64 `json:"min"`
	Max int64 `json:"max"`
}

// Covers reports whether every schema version from lo through hi lies within
// this support. A reverse from hi down to lo runs one down-migration per
// version it crosses, so only a binary whose support covers that span carries
// them all.
func (s SchemaSupport) Covers(lo, hi int64) bool {
	return s.Min <= lo && hi <= s.Max
}

// Get returns this binary's Info. It performs one ReadDir over the embedded
// migration registry to derive SchemaSupport.Max; cheap but not free, so
// callers that fan out (e.g., a tight loop) should cache the result.
func Get() (Info, error) {
	schema, err := CarriedSchemaSupport()
	if err != nil {
		return Info{}, err
	}
	return Info{
		Version:    Version,
		Commit:     Commit,
		Date:       Date,
		IsDev:      Version == "",
		FromSource: !IsRelease(Origin),
		Schema:     schema,
	}, nil
}

// Name is the version this binary goes by: the stamped Version, or "dev" for a
// build with none. `lit version` prints it, and a push records it in the
// remote's writer record. [LAW:one-source-of-truth]
func (i Info) Name() string {
	if i.IsDev {
		return "dev"
	}
	return i.Version
}

// CarriedSchemaSupport is the schema support of the migrations compiled into
// this binary: the registry's baseline through its highest migration. It is
// the one place a SchemaSupport is built from the registry, so every holder
// of this binary's support — `lit version`, a release manifest, and the
// store's own forward-compat and downgrade checks — holds the same range.
// [LAW:one-source-of-truth]
func CarriedSchemaSupport() (SchemaSupport, error) {
	registry, err := migrations.Embedded()
	if err != nil {
		return SchemaSupport{}, err
	}
	return SupportOf(registry), nil
}

// SupportOf is the schema support a migration registry gives: the baseline
// through its highest migration. A store reads its own registry's through it,
// so a store opened with another registry (a test's) supports that one.
func SupportOf(registry migrations.Registry) SchemaSupport {
	return SchemaSupport{Min: migrations.Baseline, Max: registry.MaxVersion()}
}

// BuildAge reports how long ago i.Date was stamped, relative to now. ok is
// false when Date is empty, fails to parse as RFC3339, or names a future
// instant (clock skew) — an unstamped build, or a value that cannot be
// trusted, must never render a fabricated age.
// [LAW:effects-at-boundaries] the clock is a parameter, not read internally,
// so this stays a pure function callers can test with no mocks.
func (i Info) BuildAge(now time.Time) (age time.Duration, ok bool) {
	if i.Date == "" {
		return 0, false
	}
	stamped, err := time.Parse(time.RFC3339, i.Date)
	if err != nil {
		return 0, false
	}
	age = now.Sub(stamped)
	if age < 0 {
		return 0, false
	}
	return age, true
}

// StaleSourceBuild reports whether this binary is old enough that the working
// tree it was built from has had time to land fixes it does not carry, and
// hands back the age behind that verdict so no caller re-asks BuildAge for the
// number it is about to print.
//
// This is the one predicate every staleness surface reads — `lit version`'s
// warning line, the build-status note on doctor/sync/init, and the next/backlog
// banner — so the three cannot reach different verdicts about one binary.
// [LAW:single-enforcer]
//
// MUST REPORT STALE: a source build dated at or past StaleBuildThreshold (the
// comparison is >=, so the boundary itself is stale); an Origin-unstamped build
// dated past it, since an unknown producer is read as from-source.
//
// MUST REPORT FRESH: a release build at any age — a released binary ages by
// design and is refreshed by `lit upgrade` rather than a rebuild, so warning
// there would fire forever on every released install and train its reader past
// the loud case this exists to make loud; a source build inside the threshold;
// and a source build whose Date is absent, unparseable, or in the future,
// because BuildAge refuses to hand back an age it cannot stand behind and a
// staleness claim is exactly a claim about age.
func (i Info) StaleSourceBuild(now time.Time) (age time.Duration, stale bool) {
	age, ok := i.BuildAge(now)
	return age, ok && i.FromSource && age >= StaleBuildThreshold
}
