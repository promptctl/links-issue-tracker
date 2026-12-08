package cli

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"text/tabwriter"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"golang.org/x/sync/errgroup"
)

// runStores lists every discovered lit store beneath the given roots, one
// canonical storage directory per line, sorted. With no roots it scans the
// current directory.
//
// [CLI] stdout carries one machine-parseable path per line and nothing else, so
// the output composes into a pipeline; a scan that finds no stores exits 0 with
// empty output rather than reporting an error. Locations stream line by line as
// they are formatted: a write failure (a closed downstream pipe) stops with a
// non-zero exit after the lines already emitted, the standard streaming-CLI
// contract, rather than buffering the whole scan in memory to flush at once.
func runStores(ctx context.Context, inv Invocation, args []string) error {
	stdout := inv.Stdout
	fs := newCobraFlagSet("stores")
	// --counts: same discovery walk over the same roots, but each store is
	// opened read-only and summarized by its ready/in-flight/blocked counts
	// rather than merely named. It is a summary projection of the discovered
	// set — a flag on stores, not a separate verb.
	counts := fs.Bool("counts", false, "Report each discovered store's ready / in-flight / blocked counts (cross-project rollup) instead of listing storage paths")
	if err := parseFlagSet(fs, args, stdout); err != nil {
		return err
	}
	// A root is a path the caller typed, so a relative one names a directory
	// under the invocation's, and no root at all means that directory itself.
	given := make([]string, 0, fs.NArg())
	for i := 0; i < fs.NArg(); i++ {
		given = append(given, fs.Arg(i))
	}
	if len(given) == 0 {
		given = []string{"."}
	}
	roots := make([]string, 0, len(given))
	for _, root := range given {
		abs, err := inv.Dir.resolve(root)
		if err != nil {
			return fmt.Errorf("resolve root %s: %w", root, err)
		}
		roots = append(roots, abs)
	}
	if *counts {
		rows, err := gatherCrossProjectRollup(ctx, inv.Env, inv.Stderr, roots)
		if err != nil {
			return err
		}
		telemetry.Record(ctx, nil, rollupMigrationCounts(rows))
		return printCrossProjectRollup(stdout, rows)
	}
	locations, err := discoverStores(ctx, inv.Env, roots)
	if err != nil {
		return err
	}
	for _, loc := range locations {
		if _, err := fmt.Fprintln(stdout, loc.StorageDir); err != nil {
			return err
		}
	}
	return nil
}

// discoverStores is the one discovery both forms of `lit stores` run: it finds
// the stores beneath roots and records on the invocation's event what the scan
// visited, so a slow scan says whether it was the walk or the stores.
func discoverStores(ctx context.Context, env environ.Env, roots []string) ([]workspace.Location, error) {
	found, err := workspace.Discover(env, roots)
	// [LAW:nothing-unseen] What the scan visited lands whether or not it
	// failed; a scan that failed has no store count, which is not a count of 0.
	telemetry.Record(ctx, nil, map[string]int{
		"discover.directories":   found.Directories,
		"discover.working_trees": found.WorkingTrees,
	})
	if err != nil {
		// [LAW:no-silent-failure] Wrap at the CLI boundary so the failure names
		// the command the operator ran, not just the workspace-layer detail.
		return nil, fmt.Errorf("discover stores: %w", err)
	}
	telemetry.Record(ctx, nil, map[string]int{"discover.stores": len(found.Locations)})
	return found.Locations, nil
}

// projectRollup is one project's row in the cross-project overview. It carries
// three outcomes, discriminated by its two error fields:
//   - Err != nil            → the store could not be read; the counts are unset.
//   - Err == nil, CloseErr == nil → read cleanly; the counts are valid.
//   - Err == nil, CloseErr != nil → read cleanly (counts valid) but the read-only
//     close warned afterward.
//
// [LAW:types-are-the-program] Splitting Err from CloseErr keeps "couldn't read the
// store" distinct from "read fine, cleanup warned" so a close fault never
// suppresses already-computed counts. rollupLocation sets CloseErr only when Err
// is nil, so the illegal Err+CloseErr combination is never constructed. StorageDir
// identifies the project in every outcome; Label is its issue-prefix name.
type projectRollup struct {
	Label      string // issue prefix from config; falls back to StorageDir
	StorageDir string
	Ready      int
	InFlight   int
	Blocked    int
	Err        error // store unreadable — counts unset
	CloseErr   error // read succeeded (counts valid) but read-only close warned
	// Migrated is what the open did to the store's shape. It is independent of
	// both errors above: a migration committed before either could happen.
	Migrated storage.Migrated
	// Config names the config in force the store's counts ran on.
	Config string
}

// gatherCrossProjectRollup discovers every lit store beneath roots and rolls each
// up read-only into its workable counts, a core's worth of stores at a time.
// [LAW:effects-at-boundaries] The discovery walk and the per-store opens/reads are
// the IO; each row's counts are a pure partition over that store's already-listed
// workable leaves. Discovery failure is fatal and loud, but a single store that
// fails to open or read becomes an error row [LAW:no-silent-failure] — surfaced,
// never skipped — so one broken store can never hide the projects that read
// cleanly.
func gatherCrossProjectRollup(ctx context.Context, env environ.Env, stderr io.Writer, roots []string) ([]projectRollup, error) {
	locations, err := discoverStores(ctx, env, roots)
	if err != nil {
		return nil, err
	}
	// The driver builds one embedded engine at a time process-wide; what a
	// store pays after its engine exists (the read's queries, classification,
	// the close) is CPU, so a core each overlaps one store's open with the
	// others' reads.
	workers := runtime.GOMAXPROCS(0)
	telemetry.Record(ctx, nil, map[string]int{"stores.rollup_workers": workers})
	rows := rollupEach(locations, workers, func(loc workspace.Location) projectRollup {
		return rollupLocation(ctx, env, stderr, loc)
	})
	for _, row := range rows {
		// Each store's counts ran on that store's own config in force, one
		// entry per store, in row order: one command reads many.
		// [LAW:nothing-unseen]
		telemetry.Append(ctx, "stores.configs", map[string]any{"stores.storage_dir": row.StorageDir, "stores.config": row.Config})
	}
	return rows, nil
}

// rollupEach rolls up every location, up to workers of them at once, and
// returns row i for location i. [LAW:one-source-of-truth] Discovery's sorted
// order is the only order: a row's place is its location's index, never the
// moment its store finished.
func rollupEach(locations []workspace.Location, workers int, rollup func(workspace.Location) projectRollup) []projectRollup {
	rows := make([]projectRollup, len(locations))
	// A plain Group, not WithContext: a store's failure is its row, never an
	// error that should cancel the stores still waiting on their open.
	var g errgroup.Group
	g.SetLimit(workers)
	for i, loc := range locations {
		g.Go(func() error {
			rows[i] = rollup(loc)
			return nil
		})
	}
	_ = g.Wait() // every task returns nil; its failure lands in its row
	return rows
}

// rollupLocation opens one discovered store read-only and counts its workable
// leaves by readiness. [LAW:no-silent-failure] Any open or read failure is captured
// into the row's Err instead of aborting the overview, so an unreadable store is a
// marked row beside the ones that read.
//
// The issue prefix makes a friendlier label than the long storage path; reading it
// here re-reads config that OpenLocationForRead also reads for the workspace_id —
// cheap read-only JSON with no drift risk, and it keeps the cross-project open on
// the single OpenLocationForRead path rather than opening the store by hand.
func rollupLocation(ctx context.Context, env environ.Env, stderr io.Writer, loc workspace.Location) (row projectRollup) {
	row = projectRollup{Label: loc.StorageDir, StorageDir: loc.StorageDir}
	if cfg, err := workspace.ReadConfig(loc.ConfigPath); err == nil && cfg.IssuePrefix != "" {
		row.Label = cfg.IssuePrefix
	}
	st, err := app.OpenLocationForRead(ctx, env, stderr, loc)
	if err != nil {
		row.Err = err
		return row
	}
	row.Migrated = storage.OpenMigration(st)
	// [LAW:no-silent-failure] A read-only close failure (e.g. the embedded Dolt
	// engine failing to release its locks) surfaces as CloseErr rather than being
	// discarded — and only when no substantive error already occurred, so it never
	// displaces an open/classify failure nor suppresses already-computed counts.
	defer func() {
		if cerr := st.Close(); cerr != nil && row.Err == nil {
			row.CloseErr = cerr
		}
	}()
	// The store's counts run on its own config in force, required_fields
	// included: the config is the store's, so a store read from anywhere
	// counts as its own clones count it. [LAW:one-source-of-truth]
	read := readConfig(ctx, env, st)
	row.Config = read.fact()
	cfg, err := read.run()
	if err != nil {
		row.Err = err
		return row
	}
	// classifyWorkable applies no focus scope, and these counts must not get
	// one. They are whole-project counts, and a project that happens to carry a
	// focus label would otherwise report "ready" totals that silently meant
	// "ready on that project's focus path" — the same number, a different fact.
	// [LAW:no-silent-failure]
	graph, err := st.ReadIssueGraph(ctx)
	if err != nil {
		row.Err = err
		return row
	}
	telemetry.Add(ctx, "stores.issues_read", graph.IssueCount())
	gathered, err := classifyWorkable(ctx, graph, cfg.Ready.RequiredFields)
	if err != nil {
		row.Err = err
		return row
	}
	inProgress, ready, blocked := partitionWorkable(gathered.rows)
	row.Ready = len(ready)
	row.InFlight = len(inProgress)
	row.Blocked = len(blocked)
	return row
}

// rollupMigrationCounts is how many of the rolled-up stores their open
// migrated, how many could not roll old migration snapshots or checkpoints off
// after the work they trail committed,
// how many were at a schema newer than this lit, how many of those this
// lit may read but not write, how many temp table files a dead writer left
// their opens collected, and how many of those collections failed. One count
// names one fact. A read open collects only when it hands off to the write
// open, which a store behind this lit's schema does.
func rollupMigrationCounts(rows []projectRollup) map[string]int {
	counts := map[string]int{"stores.migrated": 0, "stores.prune_failures": 0, "stores.schema_ahead": 0, "stores.read_only": 0,
		"stores.temp_table_files_collected": 0, "stores.temp_table_files_failures": 0}
	for _, row := range rows {
		if row.Migrated.Operability.Ahead() {
			counts["stores.schema_ahead"]++
		}
		if !row.Migrated.Operability.Writable() {
			counts["stores.read_only"]++
		}
		if row.Migrated.Snapshot != nil {
			counts["stores.migrated"]++
		}
		if row.Migrated.PruneErr != nil {
			counts["stores.prune_failures"]++
		}
		if collected := row.Migrated.TempTableFiles; collected != nil {
			counts["stores.temp_table_files_collected"] += collected.Files
			if collected.Err != nil {
				counts["stores.temp_table_files_failures"]++
			}
		}
	}
	return counts
}

// printCrossProjectRollup renders the gathered projects as an aligned table —
// per-project ready / in-flight / blocked counts and a TOTAL row summing the
// projects that read — then any unreadable stores as clearly marked error rows.
// [LAW:effects-at-boundaries] Pure projection over the rows; the only effects are
// the writes. [LAW:no-silent-failure] Error rows print after the table, loud and
// unmissable, never folded into counts they have none of.
func printCrossProjectRollup(w io.Writer, rows []projectRollup) error {
	// "No stores discovered" is a distinct state from "stores found, all empty":
	// an all-zeros TOTAL cannot tell the two apart, so say it plainly and return,
	// the way `lit backlog` says so plainly rather than printing an empty queue.
	// [LAW:no-silent-failure]
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, "(no stores discovered)")
		return err
	}

	var readable, errored []projectRollup
	for _, row := range rows {
		if row.Err != nil {
			errored = append(errored, row)
			continue
		}
		readable = append(readable, row)
	}

	// The count table describes the readable projects and its TOTAL sums exactly
	// the rows it shows. When every store errored there are no such rows, so the
	// header and a zero TOTAL are omitted rather than printed as a misleading
	// "all projects empty" picture — the self-labeled error lines stand alone.
	// [LAW:no-silent-failure]
	if len(readable) > 0 {
		tw := tabwriter.NewWriter(w, 2, 2, 2, ' ', 0)
		if _, err := fmt.Fprintln(tw, "PROJECT\tREADY\tIN-FLIGHT\tBLOCKED"); err != nil {
			return err
		}
		var totalReady, totalInFlight, totalBlocked int
		for _, row := range readable {
			totalReady += row.Ready
			totalInFlight += row.InFlight
			totalBlocked += row.Blocked
			if _, err := fmt.Fprintf(tw, "%s\t%d\t%d\t%d\n", row.Label, row.Ready, row.InFlight, row.Blocked); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(tw, "TOTAL\t%d\t%d\t%d\n", totalReady, totalInFlight, totalBlocked); err != nil {
			return err
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	for _, row := range errored {
		if _, err := fmt.Fprintf(w, "! %s: %v\n", row.StorageDir, row.Err); err != nil {
			return err
		}
	}
	// A close warning rides after the counts, marked distinctly from a read error
	// (`~` vs `!`): the store WAS read and its counts above are valid — only the
	// read-only cleanup warned. [LAW:no-silent-failure]
	for _, row := range readable {
		if row.CloseErr != nil {
			if _, err := fmt.Fprintf(w, "~ %s: close warning: %v\n", row.StorageDir, row.CloseErr); err != nil {
				return err
			}
		}
	}
	// Every row, readable or not: the open that migrated the store came before
	// any read that could fail.
	for _, row := range rows {
		for _, warning := range openWarnings(row.Migrated) {
			if _, err := fmt.Fprintf(w, "~ %s: %s", row.StorageDir, warning); err != nil {
				return err
			}
		}
	}
	return nil
}
