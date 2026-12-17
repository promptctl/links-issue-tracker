// Package conformance is the executable meaning of lit's storage contract.
//
// [storage.Store] declares shapes; shapes are not a contract. What an engine
// actually owes lit is behavior — that a missing id is NotFoundError and not a
// zero value, that an unsorted listing comes back rank-ordered, that "above Y"
// puts the issue above Y. Those facts live here, once, parameterized over "give
// me a fresh engine," so every implementation is held to the same statements
// rather than to its own test suite's idea of them.
//
// # How to use it
//
// An engine's package writes one test:
//
//	func TestConformance(t *testing.T) {
//		conformance.Run(t, func(t *testing.T, clock storage.Clock) storage.Store { return openMyEngine(t, clock) })
//	}
//
// The engine package supplies the factory, so this package imports no engine
// and an engine's construction — migrations, temp dirs, cleanup — stays that
// engine's business. [LAW:one-way-deps]
//
// # What it may and may not assert
//
// Only what a caller can observe through the contract. No case may reach past
// the interface into an engine's internals, because a case that did would be
// testing one implementation while claiming to define the contract, and the
// next engine would have to grow the internal to pass. [LAW:behavior-not-structure]
//
// Dolt's behavior is the tiebreak — not because it is the only implementation,
// but because the S0 migration state's whole gate is that nothing observable
// changes. Where a behavior is ambiguous these cases record what Dolt does
// rather than what would be tidier; where the second engine answers BETTER, it
// is moved to match rather than the contract moved to meet it, because an
// engine that is right where the other is arbitrary still reads as divergence
// to the differential oracle. Correcting one of those faults moves observable
// output, which makes it a ticket rather than a cleanup.
package conformance

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/storage/storagetest"
)

// NewEngine mints a fresh, empty engine for one case, already registered for
// cleanup with t and stamping its writes from clock. Every case gets its own: a
// suite whose cases shared a store would be pinning the order they run in as
// much as the contract.
//
// The clock is a parameter of the factory rather than something a case reaches
// for, and that is what makes honoring it mandatory: an engine that cannot be
// told what time it is cannot supply this signature, and an engine that takes
// the clock and ignores it fails the cases that pin one. No capability gates
// it, so no engine can opt out of the statements it makes reachable.
// [LAW:types-are-the-program]
type NewEngine func(t *testing.T, clock storage.Clock) storage.Store

// Run executes the whole suite against engines newEngine produces.
func Run(t *testing.T, newEngine NewEngine) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clk := newClock()
			c.run(t, context.Background(), newEngine(t, clk.read), clk)
		})
	}
}

// engineCase is one behavioral statement about the contract.
// [LAW:dataflow-not-control-flow] The suite is a table walked by one loop, so
// adding a statement is adding data — never another arm in Run.
type engineCase struct {
	name string
	run  func(t *testing.T, ctx context.Context, st storage.Store, clk *clock)
}

// clock is the instant the engine under test stamps its writes with.
//
// It runs on the real clock until a case pins it. Pinning is what makes two
// facts constructible that no real clock will hand out on demand: a run of
// writes sharing one instant, which is the tie the (created_at, id) rule exists
// to settle, and a pair of instants whose TEXT order is the reverse of their
// instant order, which is how an engine that sorts a timestamp by its spelling
// gets caught.
//
// [LAW:dataflow-not-control-flow] Pinning replaces the function rather than
// setting a "pinned" flag some branch consults, so there is one read path
// whatever a case has asked for.
type clock struct {
	mu  sync.Mutex
	now storage.Clock
}

func newClock() *clock { return &clock{now: storage.SystemClock} }

// Pin fixes the instant every subsequent stamp reads. It is not an advancing
// sequence: one contract operation may stamp several rows, and a clock that
// moved between them would make what a case asserts depend on how many times
// the engine happened to read it. [LAW:no-ambient-temporal-coupling]
func (c *clock) Pin(instant time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = func() time.Time { return instant }
}

// read is the [storage.Clock] the engine under test holds. The lock is here
// because the case writes what the engine reads, and that is shared mutable
// state however single-threaded a given case happens to be.
// [LAW:no-shared-mutable-globals]
func (c *clock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now()
}

// prefix is the cosmetic id prefix every case creates under. Cases assert on
// ids only by comparing ids the engine returned, never by predicting their
// shape — id minting is engine business.
const prefix = "conf"

// earlierInstant and laterInstant are the pair every case that pins time uses,
// and their SPELLING is why this exact pair: RFC3339Nano trims trailing zeros,
// so the earlier instant renders as the shorter string, and at the character
// where that string ends the other is still going — "Z" (0x5A) outranks any
// digit. ".12Z" therefore sorts after ".123456789Z" while denoting an instant
// three milliseconds before it.
//
// An engine that round-trips a stamp through text and then compares the text
// orders this pair backwards. That is not hypothetical: the Dolt engine keeps
// created_at in a varchar. An engine holding a real instant passes without
// noticing there was anything to get wrong. Left to a live nanosecond clock the
// collision arises about once in ten million pairs, which is why no case can
// state it without the contract's clock seam.
//
// They are fixed values rather than offsets from the real clock because a case
// that pins time is asserting about an exact stamp, and deriving one from
// time.Now would hand part of that assertion back to the clock it just took
// away. [LAW:no-ambient-temporal-coupling]
var (
	earlierInstant = time.Date(2026, 1, 1, 0, 0, 0, 120_000_000, time.UTC)
	laterInstant   = time.Date(2026, 1, 1, 0, 0, 0, 123_456_789, time.UTC)
)

var cases = []engineCase{
	{"create_read_roundtrip", createReadRoundtrip},
	{"create_defaults", createDefaults},
	{"create_requires_title", createRequiresTitle},
	{"an_update_moving_a_title_or_lane_onto_a_line_break_is_refused", anUpdateMovingATitleOrLaneOntoALineBreakIsRefused},
	{"restating_the_stored_title_and_lane_is_no_change", restatingTheStoredTitleAndLaneIsNoChange},
	{"create_normalizes_topic", createNormalizesTopic},
	{"create_under_missing_parent_is_not_found", createUnderMissingParent},
	{"get_missing_issue_is_not_found", getMissingIssue},
	{"apply_field_patch", applyFieldPatch},
	{"an_assignee_no_filter_can_select_is_refused", anAssigneeNoFilterCanSelectIsRefused},
	{"apply_status_transition", applyStatusTransition},
	{"apply_missing_issue_is_not_found", applyMissingIssue},
	{"apply_to_container_is_refused", applyToContainer},
	{"apply_to_frozen_names_the_thaw", applyToFrozenNamesTheThaw},
	{"container_state_follows_live_children", containerStateFollowsLiveChildren},
	{"history_records_mutations", historyRecordsMutations},
	{"a_move_records_its_event", aMoveRecordsItsEvent},
	{"verbs_follow_categories_under_a_custom_set", verbsFollowCategoriesUnderACustomSet},
	{"an_apply_carries_tickets_onto_its_statuses", anApplyCarriesTicketsOntoItsStatuses},
	{"an_apply_refuses_a_rename_across_categories", anApplyRefusesARenameAcrossCategories},
	{"every_editable_field_records_history", everyEditableFieldRecordsHistory},
	{"a_new_checkout_taking_a_ticket_records", takeoverByANewCheckoutRecords},
	{"a_reported_handover_is_the_one_recorded", aReportedHandoverIsTheOneRecorded},
	{"an_event_holds_its_changes_in_key_order", anEventHoldsItsChangesInKeyOrder},
	{"a_write_on_a_slow_clock_sorts_after_the_history_it_saw", aWriteOnASlowClockSortsAfterTheHistoryItSaw},
	{"a_stamp_is_past_the_newest_instant_not_the_newest_spelling", aStampIsPastTheNewestInstantNotTheNewestSpelling},
	{"one_issues_history_matches_the_whole_log", oneIssuesHistoryMatchesTheWholeLog},
	{"list_defaults_to_rank_order", listDefaultsToRankOrder},
	{"list_filters_select", listFiltersSelect},
	{"list_by_parent", listByParent},
	{"list_hides_archived_and_deleted", listHidesArchivedAndDeleted},
	{"list_sorts_and_limits", listSortsAndLimits},
	{"list_breaks_sort_ties_by_id", listBreaksSortTiesByID},
	{"list_orders_by_each_value_key", listOrdersByEachValueKey},
	{"list_sorts_status_by_derived_state", listSortsStatusByDerivedState},
	{"stamps_come_from_the_clock_the_engine_was_given", stampsComeFromTheClock},
	{"list_orders_timestamps_by_instant_not_spelling", listOrdersTimestampsByInstant},
	{"events_are_totally_ordered", eventsAreTotallyOrdered},
	{"relations_and_comments_are_totally_ordered", relationsAndCommentsAreTotallyOrdered},
	{"adjacency_holds_what_its_edges_name", adjacencyHoldsWhatItsEdgesName},
	{"the_graph_answers_as_the_engine_does", theGraphAnswersAsTheEngineDoes},
	{"tree_order_reads_containers_a_row_does_not_show", treeOrderReadsContainersARowDoesNotShow},
	{"rank_intents_reorder", rankIntentsReorder},
	{"rank_intents_resolve_across_frames", rankIntentsResolveAcrossFrames},
	{"rank_to_edge_stays_inside_its_frame", rankToEdgeStaysInsideItsFrame},
	{"rank_to_edge_ignores_a_deleted_frame_mate", rankToEdgeIgnoresADeletedFrameMate},
	{"a_restore_sorts_just_before_a_create_that_took_its_place", aRestoreSortsJustBeforeACreateThatTookItsPlace},
	{"restores_in_turn_each_sort_just_before_what_took_their_place", restoresInTurnEachSortJustBeforeWhatTookTheirPlace},
	{"a_restore_whose_place_is_free_returns_to_it", aRestoreWhosePlaceIsFreeReturnsToIt},
	{"create_at_top_files_inside_its_frame", createAtTopFilesInsideItsFrame},
	{"create_at_top_of_an_empty_frame_takes_a_distinct_key", createAtTopOfAnEmptyFrameTakesADistinctKey},
	{"placing_at_a_frame_edge_keeps_the_key_beside_its_frame", placingAtAFrameEdgeKeepsTheKeyBesideItsFrame},
	{"a_relative_move_keeps_every_rank_distinct", aRelativeMoveKeepsEveryRankDistinct},
	{"rank_set_imposes_order", rankSetImposesOrder},
	{"rank_set_stays_inside_its_frame", rankSetStaysInsideItsFrame},
	{"rank_set_over_a_whole_frame_permutes_its_keys", rankSetOverAWholeFramePermutesItsKeys},
	{"rank_set_from_mid_frame_leads_it", rankSetFromMidFrameLeadsIt},
	{"rank_verbs_refuse_a_deleted_issue", rankVerbsRefuseADeletedIssue},
	{"a_container_lists_before_everything_inside_it", aContainerListsBeforeEverythingInsideIt},
	{"close_redirects_to_a_canonical", closeRedirectsToCanonical},
	{"follow_ups_link_both_ways", followUpsLinkBothWays},
	{"a_purge_removes_the_issue_and_everything_it_owns", aPurgeRemovesTheIssueAndEverythingItOwns},
	{"a_purge_refuses_a_container_that_holds_tickets", aPurgeRefusesAContainerThatHoldsTickets},
	{"a_purge_of_a_missing_issue_is_not_found", aPurgeOfAMissingIssueIsNotFound},
	{"a_purged_id_is_never_minted_again", aPurgedIDIsNeverMintedAgain},
	{"comments_roundtrip", commentsRoundtrip},
	{"a_plan_review_judges_one_version", aPlanReviewJudgesOneVersion},
	{"a_config_apply_is_decided_against_the_config_in_force", aConfigApplyIsDecidedAgainstTheConfigInForce},
	{"labels_roundtrip", labelsRoundtrip},
	{"a_ticket_has_its_epics_labels_while_under_them", aTicketHasItsEpicsLabelsWhileUnderThem},
	{"an_inherited_label_is_removed_from_its_epic", anInheritedLabelIsRemovedFromItsEpic},
	{"relations_roundtrip", relationsRoundtrip},
	{"relations_batch_buckets_edges", relationsBatchBucketsEdges},
	{"parent_by_child_maps_every_child", parentByChildMapsEveryChild},
	{"a_lane_family_is_the_issue_and_what_is_filed_beside_it", aLaneFamilyIsTheIssueAndWhatIsFiledBesideIt},
	{"a_lane_family_reads_what_the_backlog_reads", aLaneFamilyReadsWhatTheBacklogReads},
	{"an_unfiled_lane_family_keeps_laneless_children_independent", anUnfiledLaneFamilyKeepsLanelessChildrenIndependent},
	{"rank_inversions_read_tree_order", rankInversionsReadTreeOrder},
	{"interleaved_epics_hold_no_rank_inversion", interleavedEpicsHoldNoRankInversion},
	{"parent_wiring", parentWiring},
	{"every_ticket_lives_inside_a_container", everyTicketLivesInsideAContainer},
	{"an_import_file_that_breaks_a_rule_is_refused_whole", anImportFileThatBreaksARuleIsRefusedWhole},
	{"an_import_file_refused_at_a_write_writes_nothing", anImportFileRefusedAtAWriteWritesNothing},
	{"the_hierarchy_stays_a_tree", theHierarchyStaysATree},
	{"blocks_never_runs_along_the_hierarchy", blocksNeverRunsAlongTheHierarchy},
	{"blocks_never_orders_two_leaves_of_one_epic", blocksNeverOrdersTwoLeavesOfOneEpic},
	{"topics_derive_from_issues", topicsDeriveFromIssues},
	{"issue_identities_cover_every_row", issueIdentitiesCoverEveryRow},
	{"export_carries_whole_store", exportCarriesWholeStore},
	{"bulk_apply_creates_and_updates", bulkApplyCreatesAndUpdates},
	{"bulk_file_orders_its_rank_top_documents", bulkFileOrdersItsRankTopDocuments},
	{"bulk_file_ranks_a_create_at_the_top_of_its_epic", bulkFileRanksACreateAtTheTopOfItsEpic},
	{"a_bulk_file_reparents_its_update_documents", aBulkFileReparentsItsUpdateDocuments},
	{"a_bulk_file_read_out_of_the_store_goes_back_in_as_a_no_op", aBulkFileReadOutOfTheStoreGoesBackInAsANoOp},
	{"a_read_out_file_keeps_what_other_writers_changed", aReadOutFileKeepsWhatOtherWritersChanged},
	{"a_bulk_file_stating_a_parent_cycle_writes_nothing", aBulkFileStatingAParentCycleWritesNothing},
	{"a_refused_reparent_applies_no_document", aRefusedReparentAppliesNoDocument},
	{"a_bulk_file_is_judged_on_the_hierarchy_it_ends_with", aBulkFileIsJudgedOnTheHierarchyItEndsWith},
	{"a_bulk_file_clears_a_parent_with_an_empty_one", aBulkFileClearsAParentWithAnEmptyOne},
	{"a_bulk_file_ranks_issues_in_the_frame_it_moves_them_to", aBulkFileRanksIssuesInTheFrameItMovesThemTo},
	{"a_bulk_file_judges_its_blocked_by_on_the_hierarchy_it_ends_with", aBulkFileJudgesItsBlockedByOnTheHierarchyItEndsWith},
	{"a_bulk_file_wires_a_dependency_chain_across_existing_issues", aBulkFileWiresADependencyChainAcrossExistingIssues},
	{"a_bulk_file_closing_a_dependency_cycle_changes_nothing", aBulkFileClosingADependencyCycleChangesNothing},
	{"a_bulk_file_replaces_a_blocked_by_set_whole", aBulkFileReplacesABlockedBySetWhole},
	{"a_bulk_file_stating_blocked_by_on_a_missing_issue_is_refused", aBulkFileStatingBlockedByOnAMissingIssueIsRefused},
	{"a_bulk_file_judges_an_updates_blocked_by_on_the_hierarchy_it_ends_with", aBulkFileJudgesAnUpdatesBlockedByOnTheHierarchyItEndsWith},
	{"a_bulk_file_refusal_names_the_target_as_the_file_states_it", aBulkFileRefusalNamesTheTargetAsTheFileStatesIt},
	{"import_tree_maps_local_ids", importTreeMapsLocalIDs},
	{"attribution_stamps_events", attributionStampsEvents},
	{"observers_hear_every_change", observersHearEveryChange},
	{"local_issue_count_tracks_creates", localIssueCountTracksCreates},
	{"a_create_is_written_by_its_actor", aCreateIsWrittenByItsActor},
}

// Every row a create writes — its created event, its parent edge, its labels —
// names the create's actor, trimmed, and "unknown" when the caller named none.
func aCreateIsWrittenByItsActor(t *testing.T, ctx context.Context, st storage.Store, _ *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	for _, tc := range []struct{ actor, want string }{{" ada ", "ada"}, {"", "unknown"}} {
		issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("filed"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, Labels: []string{"perf"}, Actor: tc.actor})
		export, err := st.Export(ctx)
		if err != nil {
			t.Fatalf("Export() error = %v", err)
		}
		var authors []string
		for _, event := range export.Events {
			if event.IssueID == issue.ID && event.Action == model.ActionCreated {
				authors = append(authors, "event "+event.Actor.Raw())
			}
		}
		for _, rel := range export.Relations {
			if rel.SrcID == issue.ID && rel.Type == model.RelParentChild {
				authors = append(authors, "parent "+rel.CreatedBy.Raw())
			}
		}
		for _, label := range export.Labels {
			if label.IssueID == issue.ID {
				authors = append(authors, "label "+label.CreatedBy.Raw())
			}
		}
		if want := []string{"event " + tc.want, "parent " + tc.want, "label " + tc.want}; !slices.Equal(authors, want) {
			t.Errorf("create with actor %q wrote rows by %q, want %q", tc.actor, authors, want)
		}
	}
}

func createReadRoundtrip(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: model.TypeEpic})
	created := mustCreate(t, ctx, st, storage.CreateIssueInput{
		Title:       storage.MustParseTitle("  Renderer cleanup  "),
		Description: "  drop the legacy pass  ",
		Prompt:      "  do the thing  ",
		Plan:        "  cut the pass, delete its flag  ",
		IssueType:   model.TypeBug,
		Topic:       "renderer",
		Priority:    model.PriorityUrgent,
		Assignee:    "ada",
		Lane:        storage.MustParseLane("left"),
		Labels:      []string{"perf"},
		ParentID:    epic.ID,
	})

	// Surrounding whitespace is stripped on the way in, so what a reader sees
	// is what a subsequent search or exact-match filter can find.
	if created.Title != "Renderer cleanup" {
		t.Errorf("Title = %q, want the trimmed title", created.Title)
	}
	if created.Description != "drop the legacy pass" {
		t.Errorf("Description = %q, want trimmed", created.Description)
	}
	if created.Prompt != "do the thing" {
		t.Errorf("Prompt = %q, want trimmed", created.Prompt)
	}
	if created.Plan != "cut the pass, delete its flag" {
		t.Errorf("Plan = %q, want trimmed", created.Plan)
	}

	read, err := st.GetIssue(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetIssue(%q) error = %v", created.ID, err)
	}
	// A read is the same record, not a similar one: an engine that dropped or
	// re-derived a field on the way back out would be losing authored data.
	for _, field := range []struct {
		name      string
		got, want string
	}{
		{"ID", read.ID.Raw(), created.ID.Raw()},
		{"Title", read.Title.Raw(), created.Title.Raw()},
		{"Description", read.Description, created.Description},
		{"Prompt", read.Prompt, created.Prompt},
		{"Plan", read.Plan, created.Plan},
		{"Topic", read.Topic.Raw(), created.Topic.Raw()},
		{"Assignee", read.Assignee.Raw(), created.Assignee.Raw()},
		{"Lane", read.Lane.Raw(), created.Lane.Raw()},
		{"IssueType", string(read.IssueType), string(model.TypeBug)},
		{"State", string(read.StatusName()), "open"},
	} {
		if field.got != field.want {
			t.Errorf("GetIssue %s = %q, want %q", field.name, field.got, field.want)
		}
	}
	if read.Priority != model.PriorityUrgent {
		t.Errorf("Priority = %v, want urgent", read.Priority)
	}
	if strings.Join(model.RawTexts(read.Labels), ",") != "perf" {
		t.Errorf("Labels = %v, want [perf]", read.Labels)
	}
	if read.Rank == "" {
		t.Error("Rank is empty; every issue must land somewhere in the order")
	}
}

func createDefaults(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// Saying nothing about type or placement must reach the product defaults,
	// since that is the path every non-interactive creation surface takes. The
	// epic is the home every leaf needs; it leads the listing as the container
	// of everything filed below.
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("unspecified"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	if issue.IssueType != model.TypeTask {
		t.Errorf("IssueType = %q, want task for an unspecified type", issue.IssueType)
	}
	if issue.StatusName() != "open" {
		t.Errorf("State = %q, want open", issue.StatusName())
	}
	if issue.Priority != model.PriorityNormal {
		t.Errorf("Priority = %v, want normal", issue.Priority)
	}

	// RankBottom is the zero value, so a second create files below the first.
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	assertOrder(t, ctx, st, "default placement appends", epic.ID, issue.ID, second.ID)

	top := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("top"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, Placement: storage.RankTop})
	assertOrder(t, ctx, st, "RankTop leads", epic.ID, top.ID, issue.ID, second.ID)
}

func createRequiresTitle(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// The leaf is filed under an epic so the title is the only thing wrong with
	// it: a refusal here has to be the title's. A create's title is parsed where
	// it enters, so the one unparsed title an engine can be handed is the zero
	// value, and it must be refused rather than stored as the empty title.
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	before := mustList(t, ctx, st, storage.ListIssuesFilter{IncludeDeleted: true, IncludeArchived: true})
	_, err := st.CreateIssue(ctx, storage.CreateIssueInput{Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	assertRefused(t, err, "CreateIssue(zero title)")
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Title: storage.MustParseTitle("laneless"), Topic: "core", ParentID: epic.ID}); err == nil {
		t.Error("CreateIssue(zero lane) error = nil, want a refusal: a lane no parser made is not the default lane")
	}
	if after := mustList(t, ctx, st, storage.ListIssuesFilter{IncludeDeleted: true, IncludeArchived: true}); len(after) != len(before) {
		t.Errorf("issues after the refused creates = %d, want %d", len(after), len(before))
	}
}

// anUpdateMovingATitleOrLaneOntoALineBreakIsRefused: a title or lane holding a
// line break breaks every line-oriented listing, so a write that would store
// one is refused, and the refusal is checked on the stored row.
func anUpdateMovingATitleOrLaneOntoALineBreakIsRefused(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("work"), Lane: storage.MustParseLane("east"), Topic: "core", ParentID: epic.ID})
	for _, tc := range []struct {
		name  string
		patch func(string) storage.UpdateIssueInput
		raws  []string
	}{
		{"title", func(v string) storage.UpdateIssueInput { return storage.UpdateIssueInput{Title: &v} }, []string{"two\nlines", "two\r\nlines", "   "}},
		{"lane", func(v string) storage.UpdateIssueInput { return storage.UpdateIssueInput{Lane: &v} }, []string{"two\nlanes", "cr\rlane"}},
	} {
		for _, raw := range tc.raws {
			_, err := st.Apply(ctx, issue.ID, storage.Change{Actor: "ada", Fields: tc.patch(raw)})
			assertRefused(t, err, fmt.Sprintf("Apply(%s %q)", tc.name, raw))
		}
	}
	read, err := st.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue error = %v", err)
	}
	if read.Title != "work" || read.Lane != "east" {
		t.Errorf("after the refused updates: title %q, lane %q; want work, east", read.Title, read.Lane)
	}
}

// restatingTheStoredTitleAndLaneIsNoChange: an update that states the text the
// issue already holds moves nothing, so it records no change and bumps no
// stamp.
func restatingTheStoredTitleAndLaneIsNoChange(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("work"), Lane: storage.MustParseLane("east"), Topic: "core", ParentID: epic.ID})
	title, lane := "  work ", "east"
	got, err := st.Apply(ctx, issue.ID, storage.Change{Actor: "ada", Fields: storage.UpdateIssueInput{Title: &title, Lane: &lane}})
	if err != nil {
		t.Fatalf("Apply(restated title and lane) error = %v", err)
	}
	if len(got.Fields) != 0 || !got.Issue.UpdatedAt.Equal(issue.UpdatedAt) {
		t.Errorf("changes %v, UpdatedAt %s; want none and the create's %s: restating moves nothing", got.Fields, got.Issue.UpdatedAt, issue.UpdatedAt)
	}
}

// createNormalizesTopic pins the topic as already-canonical by the time it is
// stored. The vocabulary is DERIVED from what issues carry, and a topic that
// reached storage in one spelling could never be found under another — so
// normalizing is the store's job, not each caller's, and a name too short to
// be one is refused rather than stored. [LAW:parse-dont-validate]
func createNormalizesTopic(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// The epic shares the leaf's topic so the vocabulary below is one name.
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "renderer-cleanup", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("shaped"), Lane: storage.DefaultLane, Topic: "  Renderer Cleanup  ", ParentID: epic.ID})
	if issue.Topic != "renderer-cleanup" {
		t.Errorf("Topic = %q, want the normalized renderer-cleanup", issue.Topic)
	}
	topics, err := st.ListTopics(ctx)
	if err != nil {
		t.Fatalf("ListTopics error = %v", err)
	}
	assertStrings(t, "topics after a normalized create", topics, []string{"renderer-cleanup"})

	// Filed under the epic so the topic is the only fault the refusal can be
	// about.
	for _, topic := range []string{"", "   ", "ab", "-!-", strings.Repeat("a", 31)} {
		_, err := st.CreateIssue(ctx, storage.CreateIssueInput{Title: storage.MustParseTitle("unnamed"), Lane: storage.DefaultLane, Topic: topic, ParentID: epic.ID, Prefix: prefix})
		assertRefused(t, err, fmt.Sprintf("CreateIssue(topic=%q)", topic))
	}
}

func createUnderMissingParent(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	_, err := st.CreateIssue(ctx, storage.CreateIssueInput{Title: storage.MustParseTitle("orphan"), Lane: storage.DefaultLane, Topic: "core", ParentID: "no-such-issue"})
	assertNotFound(t, err, "issue", "CreateIssue under a missing parent")
}

func getMissingIssue(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	_, err := st.GetIssue(ctx, "no-such-issue")
	assertNotFound(t, err, "issue", "GetIssue")

	_, err = st.GetIssueDetail(ctx, "no-such-issue")
	assertNotFound(t, err, "issue", "GetIssueDetail")
}

func applyFieldPatch(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("before"), Lane: storage.DefaultLane, Topic: "core", Assignee: "ada", ParentID: epic.ID})

	title := "after"
	priority := model.PriorityUrgent
	updated, err := st.Apply(ctx, issue.ID, storage.Change{
		Actor:  "grace",
		Fields: storage.UpdateIssueInput{Title: &title, Priority: &priority, Reason: "sharpened"},
	})
	if err != nil {
		t.Fatalf("Apply field patch error = %v", err)
	}
	if updated.Issue.Title != "after" || updated.Issue.Priority != model.PriorityUrgent {
		t.Errorf("Apply returned %q/%v, want after/urgent", updated.Issue.Title, updated.Issue.Priority)
	}
	// A nil pointer means "leave alone", so an untouched field survives a patch
	// that never mentions it. This is the whole reason the patch is pointers.
	if updated.Issue.Assignee != "ada" {
		t.Errorf("Assignee = %q, want the untouched ada", updated.Issue.Assignee)
	}

	read, err := st.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue after patch error = %v", err)
	}
	if read.Title != "after" {
		t.Errorf("patch did not persist: Title = %q", read.Title)
	}
}

// anAssigneeNoFilterCanSelectIsRefused pins that no write stores an assignee
// carrying a comma. Every assignee filter reads a comma as the separator
// between names, so "Doe, J" stored would select Doe's and J's tickets and
// never this one. Create, the field update, and start are each tried, and each
// refusal is checked on the stored row: a write that errored and still landed
// would pass an error-only check.
func anAssigneeNoFilterCanSelectIsRefused(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("work"), Lane: storage.DefaultLane, Topic: "core", Assignee: "ada", ParentID: epic.ID})
	before := mustList(t, ctx, st, storage.ListIssuesFilter{IncludeDeleted: true, IncludeArchived: true})
	comma := "Doe, J"

	_, err := st.CreateIssue(ctx, storage.CreateIssueInput{Title: storage.MustParseTitle("comma"), Lane: storage.DefaultLane, Topic: "core", Assignee: comma, ParentID: epic.ID, Prefix: prefix})
	assertRefused(t, err, "CreateIssue(assignee "+comma+")")
	_, err = st.Apply(ctx, issue.ID, storage.Change{Actor: "ada", Fields: storage.UpdateIssueInput{Assignee: &comma}})
	assertRefused(t, err, "Apply(update assignee "+comma+")")
	_, err = st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: comma}, Actor: comma})
	assertRefused(t, err, "Apply(start as "+comma+")")

	if after := mustList(t, ctx, st, storage.ListIssuesFilter{IncludeDeleted: true, IncludeArchived: true}); len(after) != len(before) {
		t.Errorf("issues after the refused create = %d, want %d", len(after), len(before))
	}
	read, err := st.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue error = %v", err)
	}
	if read.Assignee != "ada" || read.StatusName() != "open" {
		t.Errorf("after the refused update and start: assignee %q, state %q; want ada, open", read.Assignee, read.StatusName())
	}
}

func applyStatusTransition(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("work"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	started, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"})
	if err != nil {
		t.Fatalf("Apply start error = %v", err)
	}
	if started.Issue.StatusName() != "plan" {
		t.Errorf("State after start = %q, want in_progress", started.Issue.StatusName())
	}
	// Start is the one action that rewrites ownership, which is why it is the
	// one variant carrying an assignee.
	if started.Issue.Assignee != "ada" {
		t.Errorf("Assignee after start = %q, want ada", started.Issue.Assignee)
	}

	done, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Done{}, Actor: "ada"})
	if err != nil {
		t.Fatalf("Apply done error = %v", err)
	}
	if done.Issue.StatusName() != "closed" {
		t.Errorf("State after done = %q, want closed", done.Issue.StatusName())
	}

	reopened, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Reopen{}, Actor: "ada"})
	if err != nil {
		t.Fatalf("Apply reopen error = %v", err)
	}
	if reopened.Issue.StatusName() != "open" {
		t.Errorf("State after reopen = %q, want open", reopened.Issue.StatusName())
	}
}

func applyMissingIssue(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	_, err := st.Apply(ctx, "no-such-issue", storage.Change{Action: model.Start{}, Actor: "ada"})
	assertNotFound(t, err, "issue", "Apply")
}

func applyToContainer(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	// An epic with children has no status of its own — its state is derived
	// from theirs — so acting on it directly is refused with an error the CLI
	// dispatches on, never quietly ignored.
	_, err := st.Apply(ctx, epic.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"})
	var containerErr model.ContainerActionError
	if !errors.As(err, &containerErr) {
		t.Fatalf("Apply to a container error = %v, want ContainerActionError", err)
	}
	if containerErr.ID != epic.ID {
		t.Errorf("ContainerActionError.ID = %q, want %q", containerErr.ID, epic.ID)
	}
}

// applyToFrozenNamesTheThaw pins the refusal a status action meets on an
// archived or deleted issue: the issue's state and the command that returns it
// to the flow, with no verb of the refused action in it. Reopen is the action
// under test because its persisted name, reopen, is a command lit does not have.
//
// It lives in the conformance suite because each engine reaches the refusal
// through its own planning path, and a test beside either one would let the
// other wrap or replace it. Here both answer to the same statement.
// [LAW:single-enforcer]
func applyToFrozenNamesTheThaw(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	for _, tc := range []struct {
		freeze model.RetentionAction
		state  string
		thaw   string
	}{
		{model.Archive{}, "archived", "unarchive"},
		{model.Delete{}, "deleted", "restore"},
	} {
		epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
		issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle(tc.state), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
		if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: tc.freeze, Actor: "ada"}); err != nil {
			t.Fatalf("%s error = %v", tc.freeze.Name(), err)
		}
		_, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Reopen{}, Actor: "ada"})
		var frozen model.FrozenIssueError
		if !errors.As(err, &frozen) {
			t.Fatalf("Apply(Reopen) to a %s issue error = %v, want FrozenIssueError", tc.state, err)
		}
		want := fmt.Sprintf("issue %s is %s, so its status cannot change: run `lit %s %s` first", issue.ID, tc.state, tc.thaw, issue.ID)
		if err.Error() != want {
			t.Errorf("Apply(Reopen) to a %s issue error = %q, want %q", tc.state, err.Error(), want)
		}
	}
}

// containerStateFollowsLiveChildren pins the one rule that decides what an
// epic's derived state is about. A container in the flow reads only children
// in the flow, so archiving the last unfinished child finishes the epic; a
// container that is itself out of the flow keeps its whole child set, so an
// archived epic stays the state it had when it left instead of collapsing.
func containerStateFollowsLiveChildren(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	finished := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("finished"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	unfinished := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("unfinished"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	if _, err := st.Apply(ctx, finished.ID, storage.Change{Action: model.Done{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply done error = %v", err)
	}
	assertState(t, ctx, st, epic.ID, model.CategoryActive, "one of two children done")

	// Archiving the unfinished child takes it out of the epic's reading, so
	// what is left is all done.
	if _, err := st.Apply(ctx, unfinished.ID, storage.Change{Action: model.Archive{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply archive child error = %v", err)
	}
	assertState(t, ctx, st, epic.ID, model.CategoryFinished, "the only live child is done")

	// Archiving the epic freezes its reading: every child counts again, so
	// the state it leaves with is the state it had.
	if _, err := st.Apply(ctx, epic.ID, storage.Change{Action: model.Archive{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply archive epic error = %v", err)
	}
	assertState(t, ctx, st, epic.ID, model.CategoryActive, "an archived epic keeps its whole child set")

	// Deletion reads the same way: a deleted child leaves a live epic's
	// reading, and a deleted epic counts every child again.
	other := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("other epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	done := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("done"), Lane: storage.DefaultLane, Topic: "core", ParentID: other.ID})
	gone := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("gone"), Lane: storage.DefaultLane, Topic: "core", ParentID: other.ID})
	for _, step := range []struct {
		id     model.ID
		action model.Action
	}{{done.ID, model.Done{}}, {gone.ID, model.Delete{}}} {
		if _, err := st.Apply(ctx, step.id, storage.Change{Action: step.action, Actor: "ada"}); err != nil {
			t.Fatalf("Apply %T to %s error = %v", step.action, step.id, err)
		}
	}
	assertState(t, ctx, st, other.ID, model.CategoryFinished, "the deleted child is out of a live epic's reading")
	if _, err := st.Apply(ctx, other.ID, storage.Change{Action: model.Delete{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply delete epic error = %v", err)
	}
	assertState(t, ctx, st, other.ID, model.CategoryActive, "a deleted epic keeps its whole child set")
}

// aMoveRecordsItsEvent: a move takes a ticket to another status of its
// category under the default set. A start enters plan; a move records one
// `move` event naming the status left and the status entered, and stamps
// updated_at; a move to the status the ticket is already in records nothing;
// a move across categories, to a status the set does not define, or on an
// epic is refused; and a fresh start after a reopen enters plan again,
// whatever status the earlier run reached.
func aMoveRecordsItsEvent(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// Pinned from the start on: a write is stamped past the history it was
	// planned against, so every event here, the creates included, is stamped
	// on the one clock the case controls.
	clk.Pin(earlierInstant)
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("moved"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	statusOf := func() model.StatusName {
		t.Helper()
		read, err := st.GetIssue(ctx, issue.ID)
		if err != nil {
			t.Fatalf("GetIssue error = %v", err)
		}
		return read.StatusName()
	}
	move := func(to model.StatusName) (storage.Applied, error) {
		return st.Apply(ctx, issue.ID, storage.Change{Action: model.Move{To: to}, Actor: "ada"})
	}
	var crossing model.CategoryMoveError

	if _, err := move("impl"); !errors.As(err, &crossing) {
		t.Fatalf("move from open to impl error = %v, want a CategoryMoveError", err)
	}
	if status := statusOf(); status != "open" {
		t.Errorf("a refused move left the ticket in %q, want open", status)
	}
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply start error = %v", err)
	}
	if status := statusOf(); status != "plan" {
		t.Errorf("status after start = %q, want plan", status)
	}

	clk.Pin(laterInstant)
	before := len(mustEvents(t, ctx, st))
	moved, err := move("review")
	if err != nil {
		t.Fatalf("move error = %v", err)
	}
	events := mustEvents(t, ctx, st)
	if len(events) != before+1 {
		t.Fatalf("move wrote %d events, want 1", len(events)-before)
	}
	var recorded *model.IssueEvent
	for i := range events {
		if events[i].Action == string(model.ActionMove) {
			recorded = &events[i]
		}
	}
	if recorded == nil {
		t.Fatalf("no %q event among %+v", model.ActionMove, events)
	}
	want := []model.FieldChange{{Field: "status", From: "plan", To: "review"}}
	if !slices.Equal(recorded.Changes, want) {
		t.Errorf("move event changes = %+v, want %+v", recorded.Changes, want)
	}
	if !moved.Issue.UpdatedAt.Equal(laterInstant) {
		t.Errorf("UpdatedAt after move = %v, want %v", moved.Issue.UpdatedAt, laterInstant)
	}
	if status := statusOf(); status != "review" {
		t.Errorf("status after move = %q, want review", status)
	}

	before = len(mustEvents(t, ctx, st))
	if _, err := move("review"); err != nil {
		t.Fatalf("repeated move error = %v", err)
	}
	if after := len(mustEvents(t, ctx, st)); after != before {
		t.Errorf("a move that changed nothing wrote %d events, want none", after-before)
	}

	// A move on a clock that has not moved since the review move still lands:
	// it is stamped past the review move it was planned against.
	if _, err := move("impl"); err != nil {
		t.Errorf("a move on an unmoved clock error = %v, want it to land", err)
	}

	var unknown model.UnknownStatusError
	if _, err := move("bogus"); !errors.As(err, &unknown) {
		t.Errorf("move to an undefined status error = %v, want an UnknownStatusError", err)
	}
	var container model.ContainerActionError
	if _, err := st.Apply(ctx, epic.ID, storage.Change{Action: model.Move{To: "impl"}, Actor: "ada"}); !errors.As(err, &container) {
		t.Errorf("move on an epic error = %v, want a ContainerActionError", err)
	}

	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Reopen{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply reopen error = %v", err)
	}
	if _, err := move("impl"); !errors.As(err, &crossing) {
		t.Errorf("move on a reopened ticket error = %v, want a CategoryMoveError", err)
	}
	clk.Pin(laterInstant.Add(time.Second))
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply restart error = %v", err)
	}
	if status := statusOf(); status != "plan" {
		t.Errorf("status after a fresh start = %q, want plan", status)
	}
}

func historyRecordsMutations(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("tracked"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	title := "retitled"
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Actor: "ada", Fields: storage.UpdateIssueInput{Title: &title}}); err != nil {
		t.Fatalf("Apply error = %v", err)
	}
	// A pure no-op writes no history: the log records mutations that happened,
	// not calls that were made.
	before := len(mustEvents(t, ctx, st))
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Actor: "ada"}); err != nil {
		t.Fatalf("Apply no-op error = %v", err)
	}
	after := mustEvents(t, ctx, st)
	if len(after) != before {
		t.Errorf("no-op Apply wrote %d events, want none", len(after)-before)
	}

	// A status action whose target state AND resulting claimant already hold is
	// the same no-op: the ticket did not move, so the log does not say it did. A
	// same-state start naming a NEW owner is the reclaim path and does record,
	// which is what keeps "who took this over" answerable. This case moves the
	// assignee half; the checkout half is its own case below, and it has to be,
	// because a takeover routinely moves ONLY the checkout.
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply start error = %v", err)
	}
	before = len(mustEvents(t, ctx, st))
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply repeated start error = %v", err)
	}
	if repeated := len(mustEvents(t, ctx, st)); repeated != before {
		t.Errorf("a start that changed nothing wrote %d events, want none", repeated-before)
	}
	reclaimed, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "grace"}, Actor: "grace"})
	if err != nil {
		t.Fatalf("Apply reclaim error = %v", err)
	}
	if reclaimed.Issue.Assignee != "grace" {
		t.Errorf("Assignee after reclaim = %q, want grace", reclaimed.Issue.Assignee)
	}
	if len(mustEvents(t, ctx, st)) == before {
		t.Error("a reclaim wrote no event; the ownership change is the audit substrate")
	}

	after = mustEvents(t, ctx, st)
	var sawRetitle bool
	for _, e := range after {
		// The epic's own create is the one event here that is not the issue's.
		if e.IssueID == epic.ID {
			continue
		}
		if e.IssueID != issue.ID {
			t.Errorf("event for unexpected issue %q", e.IssueID)
		}
		for _, c := range e.Changes {
			if c.Field == "title" {
				sawRetitle = true
			}
		}
	}
	if !sawRetitle {
		t.Error("history has no title change; the field write recorded nothing")
	}
	// Oldest first is the contract, because every consumer folds it forward.
	for i := 1; i < len(after); i++ {
		if after[i].CreatedAt.Before(after[i-1].CreatedAt) {
			t.Fatalf("events are not oldest-first at index %d", i)
		}
	}
}

// everyEditableFieldRecordsHistory holds the field axis to its own promise:
// every field a patch can write, history reports. Not "the fields somebody
// remembered" — every one of them.
//
// So this walks the whole editable set rather than any one field. A per-field
// case passes for the fields that work and is never written for the one that
// does not.
func everyEditableFieldRecordsHistory(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	newType := model.TypeBug
	priority := model.PriorityUrgent
	labels := []string{"beta"}
	title, description, prompt, plan, assignee, lane := "retitled", "described", "render at 1024x768", "drop the cache", "ada", "left"
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})

	// One patch per field, each moving exactly that field, so a recorded row
	// can only have come from the field the case names.
	for _, edit := range []struct {
		field string
		patch storage.UpdateIssueInput
		want  string
	}{
		{"title", storage.UpdateIssueInput{Title: &title}, "retitled"},
		{"description", storage.UpdateIssueInput{Description: &description}, "described"},
		{"prompt", storage.UpdateIssueInput{Prompt: &prompt}, "render at 1024x768"},
		{"plan", storage.UpdateIssueInput{Plan: &plan}, "drop the cache"},
		{"issue_type", storage.UpdateIssueInput{IssueType: &newType}, "bug"},
		{"priority", storage.UpdateIssueInput{Priority: &priority}, "1"},
		{"assignee", storage.UpdateIssueInput{Assignee: &assignee}, "ada"},
		{"lane", storage.UpdateIssueInput{Lane: &lane}, "left"},
		{"labels", storage.UpdateIssueInput{Labels: &labels}, "beta"},
	} {
		issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("recorded"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeTask, ParentID: epic.ID})
		if _, err := st.Apply(ctx, issue.ID, storage.Change{Actor: "ada", Fields: edit.patch}); err != nil {
			t.Errorf("Apply %s patch error = %v", edit.field, err)
			continue
		}
		events, err := st.ListEvents(ctx, issue.ID)
		if err != nil {
			t.Fatalf("ListEvents after %s patch error = %v", edit.field, err)
		}
		var got []model.FieldChange
		for _, event := range events {
			got = append(got, event.Changes...)
		}
		index := slices.IndexFunc(got, func(c model.FieldChange) bool { return c.Field == edit.field })
		if index < 0 {
			t.Errorf("patching %s recorded %v; the write left no history of itself", edit.field, got)
			continue
		}
		if row := got[index]; row.To != edit.want {
			t.Errorf("%s change row To = %q, want %q", edit.field, row.To, edit.want)
		}
	}
}

// anEventHoldsItsChangesInKeyOrder holds every engine to an event's one stored
// form: its change rows in their key's order, field ascending, whatever order
// the write produced them in. Two engines holding one history then hold it
// alike.
func anEventHoldsItsChangesInKeyOrder(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("ordered"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeTask, ParentID: epic.ID})
	title, description, priority := "retitled", "described", model.PriorityUrgent
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Actor: "ada", Fields: storage.UpdateIssueInput{Title: &title, Priority: &priority, Description: &description}}); err != nil {
		t.Fatalf("Apply error = %v", err)
	}
	events, err := st.ListEvents(ctx, issue.ID)
	if err != nil {
		t.Fatalf("ListEvents error = %v", err)
	}
	var fields []string
	for _, change := range events[len(events)-1].Changes {
		fields = append(fields, change.Field)
	}
	if len(fields) != 3 || !slices.IsSorted(fields) {
		t.Errorf("the edit's change rows name %v, want its three fields in ascending order", fields)
	}
}

// aReportedHandoverIsTheOneRecorded holds Apply's report to the history it
// wrote. A caller announces "claim transferred: X -> Y" from the handover
// Apply returns, so the handover has to name the holder the record named
// before the start and the holder the start recorded — each half checked
// against the events, not against a second reading of the claim rule.
//
// The walk crosses every way a start can stand toward a claim: the first start
// of a ticket whose assignee was preset, which takes it from nobody; the holder
// starting it again; a second checkout taking it under the same assignee, so
// only the checkout moves; that checkout handing it to a new assignee, so only
// the assignee moves; and a done, which records a write and takes nothing.
func aReportedHandoverIsTheOneRecorded(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// Every write is on one pinned instant, as a real clock hands out at its
	// tick — Windows' does, for back-to-back writes. Each start is still the
	// newest the moment it lands, because a write is stamped past the history
	// it was planned against; left to the event ids, the tie would say nothing
	// about which start came last.
	clk.Pin(earlierInstant)
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("taken"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, Assignee: "ada"})
	start := func(assignee string) storage.Applied {
		t.Helper()
		applied, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: assignee}, Actor: assignee})
		if err != nil {
			t.Fatalf("Apply start as %s error = %v", assignee, err)
		}
		return applied
	}
	// recordedStart is the newest start event the stream wrote, found by
	// attribution rather than by position among the issue's events.
	recordedStart := func(stream string) model.IssueEvent {
		t.Helper()
		events, err := st.ListEvents(ctx, issue.ID)
		if err != nil {
			t.Fatalf("ListEvents error = %v", err)
		}
		var found []model.IssueEvent
		for _, event := range events {
			if event.Action == string(model.ActionStart) && event.Attribution.Stream().Raw() == stream {
				found = append(found, event)
			}
		}
		if len(found) == 0 {
			t.Fatalf("no start event carries stream %q among %+v", stream, events)
		}
		return found[len(found)-1]
	}

	st.AttributeTo("checkout-a")
	if first := start("ada"); first.Handover != nil {
		t.Errorf("the first start of a preset assignee reported handover %+v; nobody had taken the ticket to hand it over", *first.Handover)
	}
	byA := recordedStart("checkout-a")
	if again := start("ada"); again.Handover != nil {
		t.Errorf("the holder starting its own ticket again reported handover %+v", *again.Handover)
	}

	st.AttributeTo("checkout-b")
	taken := start("ada")
	byB := recordedStart("checkout-b")
	if byB.Attribution == byA.Attribution {
		t.Fatalf("both start events carry %+v; the store did not record the second checkout", byA.Attribution)
	}
	want := claims.Handover{
		From: claims.Claimant{Established: true, Assignee: "ada", Checkout: byA.Attribution},
		To:   claims.Claimant{Established: true, Assignee: "ada", Checkout: byB.Attribution},
	}
	if taken.Handover == nil || *taken.Handover != want {
		t.Errorf("a second checkout's takeover reported %+v, want %+v: the checkouts on the two recorded start events", taken.Handover, want)
	}

	handed := start("grace")
	var assigneeRow model.FieldChange
	for _, change := range recordedStart("checkout-b").Changes {
		if change.Field == "assignee" {
			assigneeRow = change
		}
	}
	if assigneeRow != (model.FieldChange{Field: "assignee", From: "ada", To: "grace"}) {
		t.Fatalf("the hand-off to grace recorded assignee row %+v, want ada -> grace", assigneeRow)
	}
	if handed.Handover != nil {
		t.Errorf("a new assignee in the holding checkout reported handover %+v; the holder is the checkout, and it did not change", *handed.Handover)
	}

	done, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Done{}, Actor: "grace"})
	if err != nil {
		t.Fatalf("Apply done error = %v", err)
	}
	if done.Handover != nil {
		t.Errorf("a done reported handover %+v; finishing a ticket takes nothing", *done.Handover)
	}
}

// aWriteOnASlowClockSortsAfterTheHistoryItSaw is a clone whose clock runs
// behind the history it has synced. Its phase move has to read as the phase
// the ticket is in, and its takeover of the lane, made by starting a sibling
// of the ticket the holder started, has to read as the lane's newest
// establishing event: both are read off the newest event, and a write stamped
// from the slow clock alone would sort before the history it was planned
// against (links-scale-dy46.i49). The engine also has to say it held those
// stamps back, and by how much. And the hold stops at the lane family: a
// ticket under another epic, written on the same slow clock, takes the
// clock's reading, since no lane reader compares it with this epic's events.
func aWriteOnASlowClockSortsAfterTheHistoryItSaw(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	clk.Pin(earlierInstant.Add(-time.Hour))
	elsewhere := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("other epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	stranger := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("stranger"), Lane: storage.DefaultLane, Topic: "core", ParentID: elsewhere.ID})

	clk.Pin(laterInstant)
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	held := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("held"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	sibling := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("sibling"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	st.AttributeTo("checkout-a")
	if _, err := st.Apply(ctx, held.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply start error = %v", err)
	}

	clk.Pin(earlierInstant)
	before := st.StampCorrections()
	if _, err := st.Apply(ctx, held.ID, storage.Change{Action: model.Move{To: "impl"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply move error = %v", err)
	}
	read, err := st.GetIssue(ctx, held.ID)
	if err != nil {
		t.Fatalf("GetIssue error = %v", err)
	}
	if status := read.StatusName(); status != "impl" {
		t.Errorf("status after a move on a slow clock = %q, want impl", status)
	}

	st.AttributeTo("checkout-b")
	if _, err := st.Apply(ctx, sibling.ID, storage.Change{Action: model.Start{Assignee: "grace"}, Actor: "grace"}); err != nil {
		t.Fatalf("Apply takeover start error = %v", err)
	}
	var lane []model.IssueEvent
	for _, id := range []model.ID{held.ID, sibling.ID} {
		events, err := st.ListEvents(ctx, id)
		if err != nil {
			t.Fatalf("ListEvents(%s) error = %v", id, err)
		}
		lane = append(lane, events...)
	}
	latest, found := claims.LatestEstablisher(lane)
	if !found || latest.IssueID != sibling.ID || latest.Attribution.Stream() != "checkout-b" {
		t.Errorf("the lane's newest establishing event = %+v, want checkout-b's start of %s: the takeover on a slow clock lost to the start it took over", latest, sibling.ID)
	}

	title := "touched on the slow clock"
	if _, err := st.Apply(ctx, stranger.ID, storage.Change{Fields: storage.UpdateIssueInput{Title: &title}, Actor: "grace"}); err != nil {
		t.Fatalf("Apply edit outside the family error = %v", err)
	}
	strangerEvents, err := st.ListEvents(ctx, stranger.ID)
	if err != nil {
		t.Fatalf("ListEvents(%s) error = %v", stranger.ID, err)
	}
	if edit := strangerEvents[len(strangerEvents)-1]; !edit.CreatedAt.Equal(earlierInstant) {
		t.Errorf("an edit under another epic stamped %s, want the clock's %s: the hold reached past the lane family", edit.CreatedAt, earlierInstant)
	}

	after := st.StampCorrections()
	if got := after.Count - before.Count; got != 2 {
		t.Errorf("clock readings held back by the three slow-clock writes = %d, want 2: the two in the family", got)
	}
	if lag := laterInstant.Sub(earlierInstant); after.Max <= lag {
		t.Errorf("largest stamp correction = %s, want past the clock's %s lag", after.Max, lag)
	}
}

// A stamp is held past the history by instant. The Dolt engine stores an
// instant as trimmed RFC3339Nano text, where "...05Z" outranks the later
// "...05.5Z", so a stamp read off that column's sort lands behind the event it
// was planned against. The case writes that pair into one family, then writes
// on a slow clock three ways: a create under the parent, an edit under it, and
// an edit of an issue with no parent, whose family is itself.
func aStampIsPastTheNewestInstantNotTheNewestSpelling(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	older := time.Date(2026, 1, 1, 0, 0, 5, 0, time.UTC)
	newer := older.Add(500 * time.Millisecond)
	retitle := func(id model.ID, title string) {
		t.Helper()
		if _, err := st.Apply(ctx, id, storage.Change{Fields: storage.UpdateIssueInput{Title: &title}, Actor: "ada"}); err != nil {
			t.Fatalf("Apply(%s, title) error = %v", id, err)
		}
	}
	newestEvent := func(id model.ID) model.IssueEvent {
		t.Helper()
		events, err := st.ListEvents(ctx, id)
		if err != nil {
			t.Fatalf("ListEvents(%s) error = %v", id, err)
		}
		return events[len(events)-1]
	}

	clk.Pin(older)
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	clk.Pin(newer)
	retitle(child.ID, "held past")
	retitle(epic.ID, "held past")

	clk.Pin(older.Add(-time.Hour))
	created := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("created"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	if got := newestEvent(created.ID); !got.CreatedAt.After(newer) {
		t.Errorf("a create under the parent stamped %s, want past %s", got.CreatedAt, newer)
	}
	retitle(child.ID, "edited")
	if got := newestEvent(child.ID); !got.CreatedAt.After(newer) {
		t.Errorf("an edit under the parent stamped %s, want past %s", got.CreatedAt, newer)
	}
	retitle(epic.ID, "edited")
	if got := newestEvent(epic.ID); !got.CreatedAt.After(newer) {
		t.Errorf("an edit of an issue with no parent stamped %s, want past %s", got.CreatedAt, newer)
	}
}

// takeoverByANewCheckoutRecords is the two-checkout takeover reduced to what a
// storage engine can see: one store, told it is a different checkout between
// two starts, with the SAME assignee named both times.
//
// That sameness is the whole test, and it is the common case rather than a
// corner one. A checkout driving no agent session resolves no assignee at all,
// so every checkout one person runs starts work under the identical (empty)
// identity, and two worktrees of one agent session share theirs. An engine that
// decides "did anything change" on the assignee alone reads the second
// checkout's start as a repeat of the first, writes nothing, and exits 0 — so
// the lane stays with the first checkout while the second believes it holds it,
// and both work the same ticket. [LAW:no-silent-failure]
func takeoverByANewCheckoutRecords(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("taken"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	st.AttributeTo("checkout-a")
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply start from checkout a error = %v", err)
	}
	before := len(mustEvents(t, ctx, st))

	// The holding checkout starting again still records nothing: the claimant
	// it would install is the one already standing, on both halves.
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply repeated start from checkout a error = %v", err)
	}
	if repeated := len(mustEvents(t, ctx, st)); repeated != before {
		t.Errorf("a start from the holding checkout wrote %d events, want none", repeated-before)
	}

	st.AttributeTo("checkout-b")
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply takeover start from checkout b error = %v", err)
	}
	// Found by attribution rather than by position: the assertion is that the
	// taking checkout is ON the record, which is what a claim derivation reads,
	// and that is true regardless of how two same-instant events sort.
	var takeover model.IssueEvent
	var found bool
	for _, event := range mustEvents(t, ctx, st) {
		if event.Attribution.Stream() == "checkout-b" {
			takeover, found = event, true
		}
	}
	if !found {
		t.Fatal("a takeover by a second checkout wrote no event carrying its stream: the record still names the first checkout, and nothing says otherwise")
	}
	if takeover.IssueID != issue.ID {
		t.Errorf("takeover event issue = %q, want %q", takeover.IssueID, issue.ID)
	}
	// The verb matters as much as the stream: claim derivation transfers a lane
	// only on an establishing verb, so a takeover recorded under any other one
	// would leave the lane where it was.
	if takeover.Action != string(model.ActionStart) {
		t.Errorf("takeover event action = %q, want %q", takeover.Action, model.ActionStart)
	}
}

// oneIssuesHistoryMatchesTheWholeLog holds ListEvents to the promise its
// contract doc makes: one issue's events, "ordered exactly as ListAllEvents
// orders the whole of it". Two engines answer it independently — the memory one
// reads the issue's own run of history, the SQL one queries with a predicate —
// and a divergence (the wrong issue's rows, an unsorted return, a dropped
// ordering key) would otherwise surface only as strange claim-transfer behavior
// three layers up, never as a failure against the contract that promised it.
//
// The expectation is DERIVED from ListAllEvents rather than written down,
// because agreeing with ListAllEvents is the entire promise: a hand-written
// sequence would agree with neither reader the moment an engine changed what it
// records, and would then be pinning this test's memory of the engine rather
// than the contract. [LAW:one-source-of-truth]
func oneIssuesHistoryMatchesTheWholeLog(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// Two pinned instants, the LATER one recorded first: the history arrives
	// out of instant order, as one merged from two checkouts does. A reader
	// returning its rows as recorded fails here for certain, and so does one
	// comparing the stamps' spelling, which orders this pair backwards. Inside
	// each group every event shares one stamp, so only the id tie-break orders
	// it. Ids are minted at random, so a reader ordering by id alone escapes
	// only when every earlier-instant id of the subject's happens to sort below
	// every later-instant one: seven of each, 1 run in C(14,7) = 3432.
	//
	// The creates are inside the later group, not before it: an unpinned create
	// would stamp the real instant, later than either pinned one.
	clk.Pin(laterInstant)
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	subject := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("subject"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	other := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("other"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	// Interleaved on purpose. A reader that returns the wrong issue's events,
	// and one that returns the right issue's in the wrong order, both survive a
	// history in which one issue's events happen to be contiguous.
	for _, group := range []struct {
		at     time.Time
		titles []string
	}{
		{laterInstant, []string{"one", "two", "three", "four", "five", "six"}},
		{earlierInstant, []string{"seven", "eight", "nine", "ten", "eleven", "twelve"}},
	} {
		clk.Pin(group.at)
		for _, title := range group.titles {
			for _, id := range []model.ID{subject.ID, other.ID} {
				if _, err := st.Apply(ctx, id, storage.Change{Fields: storage.UpdateIssueInput{Title: &title}, Actor: "conformance"}); err != nil {
					t.Fatalf("Apply title %q to %s error = %v", title, id, err)
				}
			}
		}
	}
	// A lifecycle verb as well as field edits, so the history under test is the
	// mixed kind a claimant is actually read out of.
	for _, id := range []model.ID{subject.ID, other.ID} {
		if _, err := st.Apply(ctx, id, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
			t.Fatalf("Apply start to %s error = %v", id, err)
		}
	}

	whole := mustEvents(t, ctx, st)
	want := sameIssueInOrder(whole, subject.ID)
	if len(want) == len(whole) {
		t.Fatalf("all %d logged events belong to %s: the case seeded nothing for a filter to exclude, so it cannot tell a filtered reader from an unfiltered one", len(whole), subject.ID)
	}

	got, err := st.ListEvents(ctx, subject.ID)
	if err != nil {
		t.Fatalf("ListEvents error = %v", err)
	}
	if !slices.EqualFunc(got, want, func(a, b model.IssueEvent) bool { return a.ID == b.ID }) {
		t.Errorf("ListEvents(%s) disagrees with the whole log narrowed to that issue:\n  listed = %v\n  narrowed = %v",
			subject.ID, eventIDsOf(got), eventIDsOf(want))
	}
}

// sameIssueInOrder narrows the whole log to one issue and puts it in the order
// the contract names — oldest first, ties broken by id. Sorting a slice that
// arrived sorted is a no-op; stating the order here is what keeps the
// expectation from inheriting ListAllEvents' ordering as an assumption instead
// of asserting the contract's own rule.
func sameIssueInOrder(all []model.IssueEvent, issueID model.ID) []model.IssueEvent {
	mine := make([]model.IssueEvent, 0, len(all))
	for _, event := range all {
		if event.IssueID == issueID {
			mine = append(mine, event)
		}
	}
	slices.SortFunc(mine, model.EventOrdering)
	return mine
}

func listDefaultsToRankOrder(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	first := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	third := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("third"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	// An unsorted listing is reproducible, not merely arbitrary: rank ascending
	// with ties broken by id, the container ahead of what it holds. Callers
	// rely on it — `lit backlog` is this order.
	assertOrder(t, ctx, st, "default listing", epic.ID, first.ID, second.ID, third.ID)
}

func listFiltersSelect(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// The epic that homes both leaves is a row like any other: it lists wherever
	// its own type, its derived state (in_progress, once the task starts) and
	// its stamps match, and nowhere a field it does not carry is asked for.
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("gamma home"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	bug := mustCreate(t, ctx, st, storage.CreateIssueInput{
		Title: storage.MustParseTitle("alpha widget"),
		Lane:  storage.DefaultLane, Topic: "renderer", IssueType: model.TypeBug, Assignee: "ada", Labels: []string{"perf", "ui"}, ParentID: epic.ID,
	})
	task := mustCreate(t, ctx, st, storage.CreateIssueInput{
		Title: storage.MustParseTitle("beta gadget"),
		Lane:  storage.DefaultLane, Topic: "parser", IssueType: model.TypeTask, Assignee: "grace", ParentID: epic.ID,
	})
	if _, err := st.Apply(ctx, task.ID, storage.Change{Action: model.Start{Assignee: "grace"}, Actor: "grace"}); err != nil {
		t.Fatalf("Apply start error = %v", err)
	}
	if _, _, err := st.AddComment(ctx, storage.AddCommentInput{IssueID: bug.ID, Body: storagetest.CommentBody(t, "note"), CreatedBy: "ada"}); err != nil {
		t.Fatalf("AddComment error = %v", err)
	}

	hasComments := true
	future := time.Now().UTC().Add(time.Hour)
	past := time.Now().UTC().Add(-time.Hour)
	for _, tc := range []struct {
		name   string
		filter storage.ListIssuesFilter
		want   []model.ID
	}{
		{"by status", storage.ListIssuesFilter{Statuses: storage.CategoryCriteria(model.CategoryActive)}, []model.ID{epic.ID, task.ID}},
		{"by type", storage.ListIssuesFilter{IssueTypes: []model.IssueType{model.TypeBug}}, []model.ID{bug.ID}},
		{"excluding a type", storage.ListIssuesFilter{ExcludeIssueTypes: []model.IssueType{model.TypeBug}}, []model.ID{epic.ID, task.ID}},
		{"by assignee", storage.ListIssuesFilter{Assignees: []string{"grace"}}, []model.ID{task.ID}},
		{"by id", storage.ListIssuesFilter{IDs: []model.ID{bug.ID}}, []model.ID{bug.ID}},
		{"by search term", storage.ListIssuesFilter{SearchTerms: []string{"widget"}}, []model.ID{bug.ID}},
		{"search matches topic too", storage.ListIssuesFilter{SearchTerms: []string{"parser"}}, []model.ID{task.ID}},
		{"by all labels", storage.ListIssuesFilter{LabelsAll: []string{"perf", "ui"}}, []model.ID{bug.ID}},
		{"by a label the issue lacks", storage.ListIssuesFilter{LabelsAll: []string{"perf", "absent"}}, nil},
		{"by comment presence", storage.ListIssuesFilter{HasComments: &hasComments}, []model.ID{bug.ID}},
		{"updated before the future", storage.ListIssuesFilter{UpdatedBefore: &future}, []model.ID{epic.ID, bug.ID, task.ID}},
		{"updated after the future", storage.ListIssuesFilter{UpdatedAfter: &future}, nil},
		{"updated after the past", storage.ListIssuesFilter{UpdatedAfter: &past}, []model.ID{epic.ID, bug.ID, task.ID}},
		// Criteria are ANDed across axes: a filter naming two axes selects the
		// intersection, so no caller can widen a listing by adding a criterion.
		{"two axes intersect", storage.ListIssuesFilter{IssueTypes: []model.IssueType{model.TypeBug}, Assignees: []string{"grace"}}, nil},
		// A slice is ORed within itself.
		{"one axis unions", storage.ListIssuesFilter{Assignees: []string{"ada", "grace"}}, []model.ID{bug.ID, task.ID}},
	} {
		got := mustList(t, ctx, st, tc.filter)
		assertIssueIDs(t, tc.name, got, tc.want)
	}
}

func listByParent(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	other := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("other epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	first := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	// The second child is itself an epic: only an epic holds children, so it is
	// the one kind of child that can parent the grandchild.
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: epic.ID})
	grandchild := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("grandchild"), Lane: storage.DefaultLane, Topic: "core", ParentID: second.ID})
	cousin := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("cousin"), Lane: storage.DefaultLane, Topic: "core", ParentID: other.ID})
	// A top-level epic nobody below names, so a parent filter has something to
	// leave out.
	mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("loose epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	if _, err := st.Apply(ctx, first.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply start error = %v", err)
	}

	for _, tc := range []struct {
		name   string
		filter storage.ListIssuesFilter
		want   []model.ID
	}{
		// Direct children only, in the canonical rank order: the grandchild
		// belongs to second, not to the epic.
		{"direct children of one parent", storage.ListIssuesFilter{ParentIDs: []model.ID{epic.ID}}, []model.ID{first.ID, second.ID}},
		{"a child can itself be a parent", storage.ListIssuesFilter{ParentIDs: []model.ID{second.ID}}, []model.ID{grandchild.ID}},
		{"a leaf parent has no children", storage.ListIssuesFilter{ParentIDs: []model.ID{cousin.ID}}, nil},
		{"parents union", storage.ListIssuesFilter{ParentIDs: []model.ID{epic.ID, other.ID}}, []model.ID{first.ID, second.ID, cousin.ID}},
		{"parent intersects another axis", storage.ListIssuesFilter{ParentIDs: []model.ID{epic.ID}, Statuses: storage.CategoryCriteria(model.CategoryActive)}, []model.ID{first.ID}},
	} {
		assertIssueIDs(t, tc.name, mustList(t, ctx, st, tc.filter), tc.want)
	}

	// An unknown parent is not a parent with no children: the listing says so
	// rather than answering with the empty list a childless parent gets.
	_, err := st.ListIssues(ctx, storage.ListIssuesFilter{ParentIDs: []model.ID{epic.ID, "no-such-issue"}})
	assertNotFound(t, err, "issue", "ListIssues under a missing parent")
}

func listHidesArchivedAndDeleted(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// The epic stays in the flow throughout, so it leads every listing below
	// whatever retention state its children are in.
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	live := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("live"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	archived := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("archived"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	deleted := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("deleted"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	if _, err := st.Apply(ctx, archived.ID, storage.Change{Action: model.Archive{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply archive error = %v", err)
	}
	if _, err := st.Apply(ctx, deleted.ID, storage.Change{Action: model.Delete{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply delete error = %v", err)
	}

	// Retention is the one axis whose default is a filter rather than an
	// absence: saying nothing means "only what is in the flow".
	assertIssueIDs(t, "default listing", mustList(t, ctx, st, storage.ListIssuesFilter{}), []model.ID{epic.ID, live.ID})
	assertIssueIDs(t, "including archived",
		mustList(t, ctx, st, storage.ListIssuesFilter{IncludeArchived: true}), []model.ID{epic.ID, live.ID, archived.ID})
	assertIssueIDs(t, "including deleted",
		mustList(t, ctx, st, storage.ListIssuesFilter{IncludeDeleted: true}), []model.ID{epic.ID, live.ID, deleted.ID})
	assertIssueIDs(t, "including both",
		mustList(t, ctx, st, storage.ListIssuesFilter{IncludeArchived: true, IncludeDeleted: true}),
		[]model.ID{epic.ID, live.ID, archived.ID, deleted.ID})
}

func listSortsAndLimits(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// Titled past its children so a title sort puts it at one end or the other
	// and never between them.
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("d"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	b := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("b"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	a := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("a"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	c := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("c"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	assertIssueIDs(t, "sorted by title ascending",
		mustList(t, ctx, st, storage.ListIssuesFilter{SortBy: []storage.SortSpec{{Field: "title"}}}),
		[]model.ID{a.ID, b.ID, c.ID, epic.ID})
	assertIssueIDs(t, "sorted by title descending",
		mustList(t, ctx, st, storage.ListIssuesFilter{SortBy: []storage.SortSpec{{Field: "title", Desc: true}}}),
		[]model.ID{epic.ID, c.ID, b.ID, a.ID})

	// Limit truncates the ordered result rather than sampling it, so a limited
	// listing is the head of the unlimited one.
	assertIssueIDs(t, "limited to two", mustList(t, ctx, st, storage.ListIssuesFilter{Limit: 2}), []model.ID{epic.ID, b.ID})
	// Zero is not a limit of zero; it is the absence of a limit.
	assertIssueIDs(t, "unlimited", mustList(t, ctx, st, storage.ListIssuesFilter{Limit: 0}), []model.ID{epic.ID, b.ID, a.ID, c.ID})

	if _, err := st.ListIssues(ctx, storage.ListIssuesFilter{SortBy: []storage.SortSpec{{Field: "nonsense"}}}); err == nil {
		t.Error("sorting by an unknown field succeeded; want an error")
	}
}

// listBreaksSortTiesByID pins the trailing id key. Every other sort case in
// this suite uses distinct values, which is exactly why none of them can catch
// an engine that leaves tied rows in whatever order it held them — and two
// engines holding them differently is what the differential oracle would read
// as divergence.
func listBreaksSortTiesByID(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// One title across four issues, the epic included: the sort key cannot
	// separate them, so the contract's tie-break is the only thing deciding the
	// order.
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("same"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	first := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("same"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("same"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	third := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("same"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	ascending := []model.ID{epic.ID, first.ID, second.ID, third.ID}
	slices.Sort(ascending)
	assertIssueIDs(t, "tied titles ordered by id",
		mustList(t, ctx, st, storage.ListIssuesFilter{SortBy: []storage.SortSpec{{Field: "title"}}}),
		ascending)

	// Descending reverses the named key, never the tie-break: id stays
	// ascending, so a caller paging a descending listing sees a stable order.
	assertIssueIDs(t, "tied titles descending still ordered by id",
		mustList(t, ctx, st, storage.ListIssuesFilter{SortBy: []storage.SortSpec{{Field: "title", Desc: true}}}),
		ascending)

	// The id key itself, descending: the one listing the trailing id key cannot
	// answer for it, since that key would put the rows back in ascending order.
	assertIssueIDs(t, "sorted by id descending",
		mustList(t, ctx, st, storage.ListIssuesFilter{SortBy: []storage.SortSpec{{Field: "id", Desc: true}}}),
		[]model.ID{ascending[3], ascending[2], ascending[1], ascending[0]})
}

// listOrdersByEachValueKey pins what each key that reads one of an issue's
// own values compares, one pair per key, against a literal order.
//
// Inside a pair every other value a key could read is equal, and the pair is
// created in the reverse of the order the key puts it in — at the earlier
// instant first — so rank and both timestamps all disagree with the key. Each
// listing takes created_at as its second key, in the key's own direction, so a
// comparison that returns nothing, or reads any other value, hands the order
// to created_at and gets it backwards both ways.
//
// Where a key's comparison has a way to go wrong that still separates the
// pair, the values are chosen to hit it. Byte-wise, an uppercase letter sorts
// before every lowercase one, so a case-folding collation reverses "Zeta" and
// "alpha", and "Zed" and "ada". "bug" sorts before "task" as text and after it
// in model.IssueTypes, the vocabulary's declared order.
func listOrdersByEachValueKey(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "keys", IssueType: model.TypeEpic})
	for _, row := range []struct {
		key string
		// first is the issue the key orders first ascending.
		first, second storage.CreateIssueInput
	}{
		{"title",
			storage.CreateIssueInput{Title: storage.MustParseTitle("Zeta"), Lane: storage.DefaultLane, Topic: "keys"},
			storage.CreateIssueInput{Title: storage.MustParseTitle("alpha"), Lane: storage.DefaultLane, Topic: "keys"}},
		{"assignee",
			storage.CreateIssueInput{Title: storage.MustParseTitle("pair"), Lane: storage.DefaultLane, Topic: "keys", Assignee: "Zed"},
			storage.CreateIssueInput{Title: storage.MustParseTitle("pair"), Lane: storage.DefaultLane, Topic: "keys", Assignee: "ada"}},
		{"topic",
			storage.CreateIssueInput{Title: storage.MustParseTitle("pair"), Lane: storage.DefaultLane, Topic: "alpha"},
			storage.CreateIssueInput{Title: storage.MustParseTitle("pair"), Lane: storage.DefaultLane, Topic: "beta"}},
		{"type",
			storage.CreateIssueInput{Title: storage.MustParseTitle("pair"), Lane: storage.DefaultLane, Topic: "keys", IssueType: model.TypeBug},
			storage.CreateIssueInput{Title: storage.MustParseTitle("pair"), Lane: storage.DefaultLane, Topic: "keys", IssueType: model.TypeTask}},
		{"priority",
			storage.CreateIssueInput{Title: storage.MustParseTitle("pair"), Lane: storage.DefaultLane, Topic: "keys", Priority: model.PriorityNormal},
			storage.CreateIssueInput{Title: storage.MustParseTitle("pair"), Lane: storage.DefaultLane, Topic: "keys", Priority: model.PriorityUrgent}},
	} {
		row.first.ParentID, row.second.ParentID = epic.ID, epic.ID
		clk.Pin(earlierInstant)
		second := mustCreate(t, ctx, st, row.second)
		clk.Pin(laterInstant)
		first := mustCreate(t, ctx, st, row.first)

		pair := []model.ID{first.ID, second.ID}
		assertIssueIDs(t, "sorted by "+row.key+" ascending",
			mustList(t, ctx, st, storage.ListIssuesFilter{IDs: pair, SortBy: []storage.SortSpec{{Field: row.key}, {Field: "created_at"}}}),
			[]model.ID{first.ID, second.ID})
		assertIssueIDs(t, "sorted by "+row.key+" descending",
			mustList(t, ctx, st, storage.ListIssuesFilter{IDs: pair, SortBy: []storage.SortSpec{{Field: row.key, Desc: true}, {Field: "created_at", Desc: true}}}),
			[]model.ID{second.ID, first.ID})
	}
}

// listSortsStatusByDerivedState pins the one sort key that does not read a
// field. "status" orders the derived lifecycle state — the same reading the
// listing's status FILTER takes — so one listing means one thing by the word,
// and a container, holding no stored status at all, is the row that makes an
// engine which regressed to the column visible.
func listSortsStatusByDerivedState(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// The two leaves live in their own epic, which the listings below leave out
	// along with the child, so the epic under test is the only container read.
	home := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("home"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	closedLeaf := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("closed leaf"), Lane: storage.DefaultLane, Topic: "core", ParentID: home.ID})
	openLeaf := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("open leaf"), Lane: storage.DefaultLane, Topic: "core", ParentID: home.ID})
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	if _, err := st.Apply(ctx, closedLeaf.ID, storage.Change{Action: model.Done{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply done error = %v", err)
	}
	if _, err := st.Apply(ctx, child.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply start error = %v", err)
	}
	assertState(t, ctx, st, epic.ID, model.CategoryActive, "its only child is in progress")

	// The child is excluded from the listing so the epic shares its bucket with
	// nothing: every row here derives a DIFFERENT state, so the epic's position
	// is decided by the sort key alone and no id tie-break can supply the right
	// answer by luck. Reading the stored column instead puts the epic at an END
	// of the listing — leading ascending on its absent value, trailing
	// descending — so both directions below fail loudly rather than one of them
	// passing either way.
	onlyLeavesAndEpic := []model.ID{closedLeaf.ID, openLeaf.ID, epic.ID}

	// Status sorts by category as work moves through them — not started,
	// active, finished — and the epic derives active, so it sorts BETWEEN the
	// two leaves in both directions.
	assertIssueIDs(t, "container sorts among the leaves ascending",
		mustList(t, ctx, st, storage.ListIssuesFilter{IDs: onlyLeavesAndEpic, SortBy: []storage.SortSpec{{Field: "status"}}}),
		[]model.ID{openLeaf.ID, epic.ID, closedLeaf.ID})

	assertIssueIDs(t, "container sorts among the leaves descending",
		mustList(t, ctx, st, storage.ListIssuesFilter{IDs: onlyLeavesAndEpic, SortBy: []storage.SortSpec{{Field: "status", Desc: true}}}),
		[]model.ID{closedLeaf.ID, epic.ID, openLeaf.ID})
}

// stampsComeFromTheClock states the clock seam itself: an engine stamps what
// the clock it was built with reads, not what the wall clock reads.
//
// It is the case every other pinned case rests on. An engine that took a clock
// and ignored it would still pass most of them — pin two instants in creation
// order and a real clock produces the same relative order by itself — so
// without this one, "the suite pins time" would be a claim about the suite
// rather than about the engine. Here the pinned instant is nowhere near now,
// so a wall-clock stamp cannot coincide with it. [LAW:verifiable-goals]
func stampsComeFromTheClock(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	clk.Pin(earlierInstant)
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "clock", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("stamped"), Lane: storage.DefaultLane, Topic: "clock", ParentID: epic.ID})

	// Both columns, because a create reads the clock once and an engine that
	// stamped only one of them from it would be half-honoring the seam.
	if !issue.CreatedAt.Equal(earlierInstant) {
		t.Errorf("CreatedAt = %s, want the pinned %s", issue.CreatedAt, earlierInstant)
	}
	if !issue.UpdatedAt.Equal(earlierInstant) {
		t.Errorf("UpdatedAt = %s, want the pinned %s", issue.UpdatedAt, earlierInstant)
	}

	// And it is the STORED stamp, not something the create's return value
	// carried out of a value the engine never wrote.
	read, err := st.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue error = %v", err)
	}
	if !read.CreatedAt.Equal(earlierInstant) {
		t.Errorf("stored CreatedAt = %s, want the pinned %s", read.CreatedAt, earlierInstant)
	}
}

// listOrdersTimestampsByInstant states that a timestamp sort key orders by the
// instant a stamp denotes, never by the text an engine happens to hold it as.
//
// Each column's pair of stamps is spelled the way [earlierInstant] describes,
// so text order is the reverse of instant order in both. The two columns order
// the pair opposite ways, and each listing takes the other column as its
// second key, in the same direction: a key that compares nothing, or reads the
// other column, hands the order to that second key and gets it backwards in
// both directions.
func listOrdersTimestampsByInstant(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// The updates' pair repeats the creates' trap past both of them: ".13Z"
	// sorts after ".1300001Z" as text while denoting the earlier instant.
	touchedInstant := time.Date(2026, 1, 1, 0, 0, 0, 130_000_000, time.UTC)
	retouchedInstant := time.Date(2026, 1, 1, 0, 0, 0, 130_000_100, time.UTC)

	// The later instant is created FIRST, so recording order and instant order
	// disagree. Creating them in instant order would let an engine that ignored
	// the clock entirely pass — its real stamps would land in the same relative
	// order the case asserts — and the case would be pinning nothing.
	// CreateIssue stamps created_at and updated_at from one read of the clock;
	// the description patches below then move updated_at alone. Each of the
	// pair is filed under its own epic: a write is stamped past the history of
	// the issues it shares a parent with, so siblings would hold the earlier
	// create past the later one and the trap would never be written. The epics
	// are stamped by the live clock, years past every pinned instant, and the
	// listings are narrowed to the pair so they decide nothing below.
	newerEpic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("newer's epic"), Lane: storage.DefaultLane, Topic: "clock", IssueType: model.TypeEpic})
	olderEpic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("older's epic"), Lane: storage.DefaultLane, Topic: "clock", IssueType: model.TypeEpic})
	clk.Pin(laterInstant)
	newer := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("created later"), Lane: storage.DefaultLane, Topic: "clock", ParentID: newerEpic.ID})
	clk.Pin(earlierInstant)
	older := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("created earlier"), Lane: storage.DefaultLane, Topic: "clock", ParentID: olderEpic.ID})

	for _, touch := range []struct {
		issue   model.Issue
		instant time.Time
	}{{newer, touchedInstant}, {older, retouchedInstant}} {
		clk.Pin(touch.instant)
		description := "touched"
		if _, err := st.Apply(ctx, touch.issue.ID, storage.Change{Fields: storage.UpdateIssueInput{Description: &description}, Actor: "ada"}); err != nil {
			t.Fatalf("Apply description error = %v", err)
		}
	}

	pair := []model.ID{older.ID, newer.ID}
	assertIssueIDs(t, "sorted by created_at ascending",
		mustList(t, ctx, st, storage.ListIssuesFilter{IDs: pair, SortBy: []storage.SortSpec{{Field: "created_at"}, {Field: "updated_at"}}}),
		[]model.ID{older.ID, newer.ID})
	assertIssueIDs(t, "sorted by created_at descending",
		mustList(t, ctx, st, storage.ListIssuesFilter{IDs: pair, SortBy: []storage.SortSpec{{Field: "created_at", Desc: true}, {Field: "updated_at", Desc: true}}}),
		[]model.ID{newer.ID, older.ID})
	assertIssueIDs(t, "sorted by updated_at ascending",
		mustList(t, ctx, st, storage.ListIssuesFilter{IDs: pair, SortBy: []storage.SortSpec{{Field: "updated_at"}, {Field: "created_at"}}}),
		[]model.ID{newer.ID, older.ID})
	assertIssueIDs(t, "sorted by updated_at descending",
		mustList(t, ctx, st, storage.ListIssuesFilter{IDs: pair, SortBy: []storage.SortSpec{{Field: "updated_at", Desc: true}, {Field: "created_at", Desc: true}}}),
		[]model.ID{older.ID, newer.ID})
}

// eventsAreTotallyOrdered pins the history ordering to (created_at, id), and
// pins each key against a run of events the other one cannot separate.
//
// Two pinned instants, several events inside each. Across the groups only the
// timestamp key can order them, and it does so against the pair whose text
// order is the reverse of their instant order, so an engine comparing the
// spelling fails here as well as in the listing. Inside a group the events
// share one stamp, so only the id tie-break is left — which is the whole
// reason the rule names a second key, and it is unreachable unless the case
// decides what time it is: on a live nanosecond clock the tie this settles
// simply never occurs, and an engine returning raw recording order passes.
// Each event of a group touches a different issue, each under its own epic:
// a write is stamped past its lane family's history, so one family's events
// never share a stamp, and a tie arises only between families — as it does
// between two clones writing at one instant.
func eventsAreTotallyOrdered(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// The creates are inside the first group, not before it: an unpinned create
	// would stamp the real instant, which is later than either pinned one, and
	// the sequence would step backwards for a reason unrelated to the rule.
	clk.Pin(earlierInstant)
	var audited []model.Issue
	for _, title := range []string{"ada", "grace", "edsger"} {
		epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle(title + "'s epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
		audited = append(audited, mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID}))
	}
	for _, group := range []struct {
		at    time.Time
		title string
	}{
		{earlierInstant, "first"},
		{laterInstant, "second"},
	} {
		clk.Pin(group.at)
		for _, issue := range audited {
			if _, err := st.Apply(ctx, issue.ID, storage.Change{Fields: storage.UpdateIssueInput{Title: &group.title}, Actor: "conformance"}); err != nil {
				t.Fatalf("apply %q to %s: %v", group.title, issue.ID, err)
			}
		}
	}

	events, err := st.ListAllEvents(ctx)
	if err != nil {
		t.Fatalf("ListAllEvents: %v", err)
	}
	if len(events) < 12 {
		t.Fatalf("got %d events, want at least the six creates plus six changes", len(events))
	}
	// Each key is asserted on its own rather than through one comparator, and
	// deliberately not through [model.EventOrdering]: that is what both
	// engines sort by, so a case checking their output against it could not
	// fail on a change to the rule itself — reverse it and engines and oracle
	// reverse together. [LAW:behavior-not-structure]
	for i := 1; i < len(events); i++ {
		prev, cur := events[i-1], events[i]
		if cur.CreatedAt.Before(prev.CreatedAt) {
			t.Errorf("events step backwards in time at index %d: %s after %s", i, cur.CreatedAt, prev.CreatedAt)
		}
		if cur.CreatedAt.Equal(prev.CreatedAt) && cur.ID <= prev.ID {
			t.Errorf("events sharing an instant are not id-ascending at index %d: %s after %s", i, cur.ID, prev.ID)
		}
	}
}

func rankIntentsReorder(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// Three epics: the top level holds only epics, so they are the frame-mates
	// a top-level reorder is read against.
	a := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("a"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	b := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("b"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	c := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("c"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	assertOrder(t, ctx, st, "as created", a.ID, b.ID, c.ID)

	move, err := st.RankAbove(ctx, c.ID, a.ID)
	if err != nil {
		t.Fatalf("RankAbove error = %v", err)
	}
	// Same-frame issues are ranked as named, so the report is the inputs
	// unchanged; it differs only when a frame forced a substitution.
	if move.MovedID != c.ID || move.AnchorID != a.ID {
		t.Errorf("RankAbove reported %+v, want moved=%s anchor=%s", move, c.ID, a.ID)
	}
	assertOrder(t, ctx, st, "after RankAbove", c.ID, a.ID, b.ID)

	if _, err := st.RankBelow(ctx, c.ID, b.ID); err != nil {
		t.Fatalf("RankBelow error = %v", err)
	}
	assertOrder(t, ctx, st, "after RankBelow", a.ID, b.ID, c.ID)

	end, err := st.RankToTop(ctx, b.ID)
	if err != nil {
		t.Fatalf("RankToTop error = %v", err)
	}
	// These three are top-level, so the frame the move was scoped to is the
	// top level and there is no substitution for a caller to report.
	if end.Frame != storage.TopLevel {
		t.Errorf("RankToTop reported frame %q, want the top level", end.Frame)
	}
	if !end.Moved {
		t.Error("RankToTop reported no move, but b was not at the top")
	}
	assertOrder(t, ctx, st, "after RankToTop", b.ID, a.ID, c.ID)

	// Ranking to an edge the issue already holds changes nothing, and the
	// contract is that the caller is told so rather than handed a success it
	// cannot distinguish from a real move. [LAW:no-silent-failure]
	end, err = st.RankToTop(ctx, b.ID)
	if err != nil {
		t.Fatalf("RankToTop of the top issue error = %v", err)
	}
	if end.Moved {
		t.Error("RankToTop of the already-top issue reported a move; want none")
	}
	assertOrder(t, ctx, st, "after a no-op RankToTop", b.ID, a.ID, c.ID)

	end, err = st.RankToBottom(ctx, b.ID)
	if err != nil {
		t.Fatalf("RankToBottom error = %v", err)
	}
	if !end.Moved {
		t.Error("RankToBottom reported no move, but b was at the top")
	}
	assertOrder(t, ctx, st, "after RankToBottom", a.ID, c.ID, b.ID)

	// An intent naming an issue that is not there is an error, never a
	// silently-dropped reorder.
	if _, err := st.RankAbove(ctx, a.ID, "no-such-issue"); err == nil {
		t.Error("RankAbove a missing anchor succeeded; want an error")
	}
	if _, err := st.RankToTop(ctx, "no-such-issue"); err == nil {
		t.Error("RankToTop of a missing issue succeeded; want an error")
	}
}

// rankToEdgeStaysInsideItsFrame is the contract behind `lit rank <child>
// --top`: the ends a child is sent to are its epic's, not the workspace's.
// Both engines must leave every issue outside the frame exactly where it was,
// and must name the frame they moved within so the caller can say which order
// changed.
func rankToEdgeStaysInsideItsFrame(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	first := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	// The outsider is an epic: nothing but an epic sits at the top level beside
	// the one under test.
	standalone := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("standalone epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})

	end, err := st.RankToTop(ctx, second.ID)
	if err != nil {
		t.Fatalf("RankToTop of a child error = %v", err)
	}
	// The frame is the epic, not the top level: a caller printing "moved to the
	// top" without this would be describing a promotion that did not happen.
	if end.Frame != storage.Frame(epic.ID) {
		t.Errorf("RankToTop of a child reported frame %q, want the epic %q", end.Frame, epic.ID)
	}
	if !end.Moved {
		t.Error("RankToTop of the second child reported no move; want one")
	}
	listed := mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertPrecedes(t, listed, second.ID, first.ID)
	// The epic itself never moved, so the standalone filed after it still
	// follows it. A child's edge move that reshuffles the top level is the
	// defect this case exists for.
	assertPrecedes(t, listed, epic.ID, standalone.ID)

	// The child now leads its frame, so the same intent is a no-op — and the
	// epic keeps its own place either way.
	end, err = st.RankToTop(ctx, second.ID)
	if err != nil {
		t.Fatalf("repeat RankToTop of a child error = %v", err)
	}
	if end.Moved {
		t.Error("RankToTop of the leading child reported a move; want none")
	}
	if end.Frame != storage.Frame(epic.ID) {
		t.Errorf("no-op RankToTop reported frame %q, want the epic %q", end.Frame, epic.ID)
	}

	// An only child holds both ends of its frame at once: there is no
	// frame-mate its position is read against, so neither end can move it.
	lone := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("lone epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	only := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("only"), Lane: storage.DefaultLane, Topic: "core", ParentID: lone.ID})
	for _, tc := range []struct {
		name string
		run  func() (storage.RankEnd, error)
	}{
		{"RankToTop", func() (storage.RankEnd, error) { return st.RankToTop(ctx, only.ID) }},
		{"RankToBottom", func() (storage.RankEnd, error) { return st.RankToBottom(ctx, only.ID) }},
	} {
		end, err := tc.run()
		if err != nil {
			t.Fatalf("%s of an only child error = %v", tc.name, err)
		}
		if end.Moved {
			t.Errorf("%s of an only child reported a move; want none", tc.name)
		}
		if end.Frame != storage.Frame(lone.ID) {
			t.Errorf("%s of an only child reported frame %q, want %q", tc.name, end.Frame, lone.ID)
		}
	}
}

// rankToEdgeIgnoresADeletedFrameMate pins that a deleted issue is not a
// frame-mate. Deleting an issue only flips its retention — the memory engine
// keeps its slot in the order forever — so an engine reading frame membership
// off slice position alone anchors against a row no view shows and reports
// stepping past something invisible. The SQL engine excludes it with
// `deleted_at IS NULL`; this case is what keeps the two answering alike.
func rankToEdgeIgnoresADeletedFrameMate(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	gone := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("gone"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	lead := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("lead"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	tail := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("tail"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	// The deleted child holds the frame's first slot, which is precisely the row
	// an unfiltered edge lookup would anchor against.
	if _, err := st.Apply(ctx, gone.ID, storage.Change{Action: model.Delete{}, Actor: "tester"}); err != nil {
		t.Fatalf("delete the leading child: %v", err)
	}

	// lead already leads every child anyone can see, so the top edge is a no-op.
	// An engine counting the deleted child as a mate reports a move here — the
	// false success RankEnd.Moved exists to prevent.
	end, err := st.RankToTop(ctx, lead.ID)
	if err != nil {
		t.Fatalf("RankToTop of the leading live child error = %v", err)
	}
	if end.Moved {
		t.Error("RankToTop of the leading live child reported a move; the only child above it is deleted")
	}
	if end.Frame != storage.Frame(epic.ID) {
		t.Errorf("RankToTop reported frame %q, want the epic %q", end.Frame, epic.ID)
	}
	assertPrecedes(t, mustList(t, ctx, st, storage.ListIssuesFilter{}), lead.ID, tail.ID)
}

// The restore cases pin where a deleted issue lands when it comes back. Rank
// counts only live issues, so while one is deleted a create filed after it
// takes its place in the order. The restored issue then sorts directly before
// that create, and no two issues share a rank. A restore whose place nobody
// took puts the issue back where it was.

func aRestoreSortsJustBeforeACreateThatTookItsPlace(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	a, b, c := bottomEpic(t, ctx, st, "a"), bottomEpic(t, ctx, st, "b"), bottomEpic(t, ctx, st, "c")
	mustRetain(t, ctx, st, c.ID, model.Delete{})
	d := bottomEpic(t, ctx, st, "d")
	mustRetain(t, ctx, st, c.ID, model.Restore{})

	assertDistinctRanks(t, mustList(t, ctx, st, storage.ListIssuesFilter{}))
	assertOrder(t, ctx, st, "after restoring c, which d was filed after", a.ID, b.ID, c.ID, d.ID)
}

func restoresInTurnEachSortJustBeforeWhatTookTheirPlace(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	a, b, c := bottomEpic(t, ctx, st, "a"), bottomEpic(t, ctx, st, "b"), bottomEpic(t, ctx, st, "c")
	mustRetain(t, ctx, st, c.ID, model.Delete{})
	d := bottomEpic(t, ctx, st, "d")
	mustRetain(t, ctx, st, d.ID, model.Delete{})
	e := bottomEpic(t, ctx, st, "e")
	mustRetain(t, ctx, st, c.ID, model.Restore{})
	mustRetain(t, ctx, st, d.ID, model.Restore{})

	assertDistinctRanks(t, mustList(t, ctx, st, storage.ListIssuesFilter{}))
	assertOrder(t, ctx, st, "after restoring c then d, each filed over by the next", a.ID, b.ID, c.ID, d.ID, e.ID)
}

func aRestoreWhosePlaceIsFreeReturnsToIt(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	a, b, c := bottomEpic(t, ctx, st, "a"), bottomEpic(t, ctx, st, "b"), bottomEpic(t, ctx, st, "c")
	mustRetain(t, ctx, st, b.ID, model.Delete{})
	d := bottomEpic(t, ctx, st, "d")
	mustRetain(t, ctx, st, b.ID, model.Restore{})

	assertDistinctRanks(t, mustList(t, ctx, st, storage.ListIssuesFilter{}))
	assertOrder(t, ctx, st, "after restoring b, whose place nobody took", a.ID, b.ID, c.ID, d.ID)
}

// bottomEpic files a top-level epic at the bottom of the core topic,
// the rank frame shared by the restore cases.
func bottomEpic(t *testing.T, ctx context.Context, st storage.Store, title string) model.Issue {
	t.Helper()
	return mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, Placement: storage.RankBottom})
}

func mustRetain(t *testing.T, ctx context.Context, st storage.Store, id model.ID, action model.RetentionAction) {
	t.Helper()
	if _, err := st.Apply(ctx, id, storage.Change{Action: action, Actor: "tester"}); err != nil {
		t.Fatalf("%s %s: %v", action.Name(), id, err)
	}
}

// createAtTopFilesInsideItsFrame is rankToEdgeStaysInsideItsFrame's creation
// twin: filing an issue at the top places it at the top of the frame it is
// filed into, never at the top of the workspace.
//
// Two epics are what make the defect visible to both engines. One epic cannot
// show it: a child filed at the top leads its siblings either way, and the
// engines represent rank too differently for the case to assert a key's value
// — the SQL store holds fractional strings, the memory engine holds positions.
// Filing at the top of two frames in turn is the observable they share. Keys
// taken from each frame leave the frames in the order they were created, so
// the first epic's new lead precedes the second's. Keys taken from the
// workspace's first rank chain off each other instead — each filing computes
// against the one before it and lands below it — so the second epic's lead
// overtakes the first's and the two frames come back inverted.
func createAtTopFilesInsideItsFrame(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// Filed in this order so that each frame's keys sit above the frame filed
	// before it, and a top-level epic holds the workspace's first key.
	outsider := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("outsider epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	firstEpic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	firstChild := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first child"), Lane: storage.DefaultLane, Topic: "core", ParentID: firstEpic.ID})
	secondEpic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	secondChild := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second child"), Lane: storage.DefaultLane, Topic: "core", ParentID: secondEpic.ID})

	firstLead := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first lead"), Lane: storage.DefaultLane, Topic: "core", ParentID: firstEpic.ID, Placement: storage.RankTop})
	secondLead := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second lead"), Lane: storage.DefaultLane, Topic: "core", ParentID: secondEpic.ID, Placement: storage.RankTop})

	listed := mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	// Each new issue leads the siblings it was filed among. True of the defect
	// as well, and asserted anyway: it is what filing at the top is for, and a
	// scoping fix that lost it would be no fix.
	assertPrecedes(t, listed, firstLead.ID, firstChild.ID)
	assertPrecedes(t, listed, secondLead.ID, secondChild.ID)
	// The two frames keep the order they were filed in. This is the assertion
	// the defect fails.
	assertPrecedes(t, listed, firstLead.ID, secondLead.ID)
	// The default placement is untouched: it still files after everything that
	// exists, which is what keeps an authored batch in its file's order.
	assertPrecedes(t, listed, firstChild.ID, secondChild.ID)

	// The top level is a frame like any other, so an epic filed at the top
	// with no parent leads the epics that share that frame.
	topLead := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("top lead"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, Placement: storage.RankTop})
	listed = mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertPrecedes(t, listed, topLead.ID, outsider.ID)
	assertPrecedes(t, listed, topLead.ID, firstEpic.ID)
}

// placingAtAFrameEdgeKeepsTheKeyBesideItsFrame is the case that separates
// "which key do I land beside" from "how much room is there beside it".
//
// The first question is about a frame: a child sent to the top of its epic
// leads its siblings and nobody else. The second is about the keyspace, and the
// keyspace is one order every frame shares. Answering the second with the
// first's scope — pairing the frame's leading key with an open bound, as though
// everything below it were free — asks for the middle of a range that is not
// empty, and hands back a key an issue outside the frame is already holding.
//
// The interleaving is what makes that reachable, and it is why this case moves
// a top-level issue before filing anything: it parks a top-level key underneath
// the epic, in the span an open bound claims is empty. Both engines are pinned
// by the same two observables — one rank per issue, and a child whose key sits
// inside its own epic's span rather than below every top-level issue. The
// memory engine has no keys to collide, and that is the point of asking it: its
// answer is the position, which is what the store's keys have to render.
func placingAtAFrameEdgeKeepsTheKeyBesideItsFrame(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	// The two top-level issues are epics, the only kind the top level holds.
	trailing := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("trailing"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	leading := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("leading"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, Placement: storage.RankTop})
	// Parks a top-level key between the two the frame's own placement would
	// otherwise treat as an empty span.
	if _, err := st.RankBelow(ctx, trailing.ID, leading.ID); err != nil {
		t.Fatalf("RankBelow(trailing, leading) error = %v", err)
	}

	lead := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("new lead"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, Placement: storage.RankTop})
	listed := mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertPrecedes(t, listed, lead.ID, child.ID)
	// The key belongs to the frame it was filed into: after the epic that holds
	// it, not below every top-level issue.
	assertPrecedes(t, listed, epic.ID, lead.ID)

	// The rank verb answers the same question and must answer it the same way.
	moved := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("moved"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	if _, err := st.RankToTop(ctx, moved.ID); err != nil {
		t.Fatalf("RankToTop(moved) error = %v", err)
	}
	listed = mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertPrecedes(t, listed, moved.ID, lead.ID)
	assertPrecedes(t, listed, epic.ID, moved.ID)
}

// createAtTopOfAnEmptyFrameTakesADistinctKey pins what filing at the top of a
// frame that holds nothing yet does — a case that looks like the one above and
// is not.
//
// An empty frame offers no member to lead and no key to sit beside, and its two
// ends name the same position, so the end a caller asked for cannot decide
// anything. What still has to hold is that the new rank belongs to that issue
// alone: an order in which two issues claim one rank is not an order, and it is
// what VerifyCandidate's rank law rejects when it rebuilds a workspace. Scoping
// the top edge to the frame is exactly what makes this reachable — the frame's
// edge reads as absent, and an engine answering "the middle of the keyspace"
// there hands the issue the key the workspace's first issue already holds. So
// an empty frame files beside the issue that frames it — just past its
// container's key, the one key such a frame does offer to sit beside, and a
// position nothing can already be using. Filing it after everything that exists
// answers the distinctness law too, but it reads as last rather than first in
// any view that orders an issue by its own position.
func createAtTopOfAnEmptyFrameTakesADistinctKey(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// The first issue in a workspace holds the opening key — the very key a
	// "middle of the keyspace" answer would hand out a second time. It and the
	// trailing issue are epics, since only an epic sits at the top level.
	first := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("childless epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	// Filed after the epic so that "beside the container" and "past everything"
	// are different positions. With the epic trailing the workspace the two
	// coincide, and the case cannot tell them apart.
	trailing := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("trailing"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	only := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("only child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, Placement: storage.RankTop})

	listed := mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertPrecedes(t, listed, first.ID, only.ID)
	assertPrecedes(t, listed, epic.ID, only.ID)
	// The first member of a frame lands beside the issue that frames it, not at
	// the end of the workspace. Filed at the end it would come back after
	// everything — which is what a view sorting a non-epic parent's child by
	// its own position would then show for an issue that asked for the top.
	assertPrecedes(t, listed, only.ID, trailing.ID)

	// The second child, filed at the top of a frame that now holds one, leads
	// it — the frame has an order to lead again.
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, Placement: storage.RankTop})
	listed = mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertPrecedes(t, listed, second.ID, only.ID)
}

// aRelativeMoveKeepsEveryRankDistinct is the four-command case: an epic, a
// top-level epic after it, and a child of the first epic after that, then the
// first epic ranked below the second. The room beside
// the anchor is measured across the whole workspace. The only key past it
// belongs to another frame, so a frame-scoped read calls the span
// open, and the midpoint of an open span is a key that other frame is holding.
//
// The memory engine cannot express that — it moves the epic to the slot after
// its anchor and every other position stands — so this case is the store being
// held to the order the memory engine already produces, and assertDistinctRanks
// is what names the failure for what it is rather than leaving the listing to
// an id tiebreak.
func aRelativeMoveKeepsEveryRankDistinct(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	standalone := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("standalone epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	if _, err := st.RankBelow(ctx, epic.ID, standalone.ID); err != nil {
		t.Fatalf("RankBelow(epic, standalone) error = %v", err)
	}
	listed := mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertPrecedes(t, listed, standalone.ID, epic.ID)
	assertPrecedes(t, listed, epic.ID, child.ID)

	// The other end, against the same interleaving.
	if _, err := st.RankAbove(ctx, epic.ID, standalone.ID); err != nil {
		t.Fatalf("RankAbove(epic, standalone) error = %v", err)
	}
	listed = mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertPrecedes(t, listed, epic.ID, standalone.ID)
	assertPrecedes(t, listed, epic.ID, child.ID)
}

// rankSetStaysInsideItsFrame pins RankSet's anchor as the representatives' own
// frame. Setting an order among one epic's children leads that epic's children
// and moves nothing outside them.
//
// The assertion is on an outsider's rank rather than on the rendered order,
// because the rendered order cannot see this bug: children sort under their
// epic whatever keys they hold, so stacking them at the front of the whole
// workspace leaves the listing identical and only the keyspace wrong. An
// outsider whose rank changed is the observable that a write reached outside
// the frame it named.
func rankSetStaysInsideItsFrame(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	outsider := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("outsider epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	c1 := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("c1"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	c2 := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("c2"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	c3 := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("c3"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	before := mustGet(t, ctx, st, outsider.ID).Rank
	epicBefore := mustGet(t, ctx, st, epic.ID).Rank

	if _, err := st.RankSet(ctx, []model.ID{c3.ID, c1.ID}); err != nil {
		t.Fatalf("RankSet among siblings error = %v", err)
	}

	// The named order holds among the siblings, and the unnamed one keeps its
	// place behind them.
	listed := mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertPrecedes(t, listed, c3.ID, c1.ID)
	assertPrecedes(t, listed, c1.ID, c2.ID)

	// Nothing outside the frame was rewritten. Neither the epic nor an unrelated
	// top-level epic was named, so neither key may move.
	if after := mustGet(t, ctx, st, outsider.ID).Rank; after != before {
		t.Errorf("rank set among an epic's children moved an outside issue: %s rank %q -> %q", outsider.ID, before, after)
	}
	if after := mustGet(t, ctx, st, epic.ID).Rank; after != epicBefore {
		t.Errorf("rank set among an epic's children moved the epic itself: rank %q -> %q", epicBefore, after)
	}
}

// rankSetOverAWholeFramePermutesItsKeys pins what rank set writes: the keys
// its frame already held, handed round in the new order, and nothing else.
//
// The fixture is built so that minting keys instead has something to land on.
// Every child of the epic is named, so no unnamed sibling anchors the stack,
// and three top-level epics are ranked above the epic, onto keys below its
// own, where a stack walking downward from just past the epic reaches them. A
// rank set that computed fresh keys there wrote one of those top-level keys
// onto a child, and sorted two of the children above their own epic.
//
// The assertions are on keys, because the rendered order cannot see either
// failure: children list under their epic whatever keys they hold. The frame's
// keys as a set, and every key outside the frame, are the same before and
// after — which on the memory engine, whose keys are rendered positions, says
// the same thing as it does on the SQL one.
func rankSetOverAWholeFramePermutesItsKeys(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	// The outsider is the far wall past the epic's key, so the room just past
	// the epic is a closed gap rather than the open end of the keyspace.
	mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("outsider epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	low := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("low"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	mid := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("mid"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	high := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("high"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	if _, err := st.RankAbove(ctx, low.ID, epic.ID); err != nil {
		t.Fatalf("RankAbove(low, epic) error = %v", err)
	}
	if _, err := st.RankAbove(ctx, mid.ID, epic.ID); err != nil {
		t.Fatalf("RankAbove(mid, epic) error = %v", err)
	}
	if _, err := st.RankBelow(ctx, high.ID, low.ID); err != nil {
		t.Fatalf("RankBelow(high, low) error = %v", err)
	}
	children := []model.Issue{
		mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("c1"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID}),
		mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("c2"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID}),
		mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("c3"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID}),
	}
	frame := map[model.ID]struct{}{}
	for _, child := range children {
		frame[child.ID] = struct{}{}
	}
	before := ranksByID(mustList(t, ctx, st, storage.ListIssuesFilter{}))

	named := []model.ID{children[2].ID, children[0].ID, children[1].ID}
	if _, err := st.RankSet(ctx, named); err != nil {
		t.Fatalf("RankSet over every child error = %v", err)
	}

	listed := mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertIssueIDs(t, "the epic's children after rank set", childrenOf(listed, frame), named)
	after := ranksByID(listed)
	var keysBefore, keysAfter []string
	for id, key := range before {
		if _, inFrame := frame[id]; inFrame {
			keysBefore = append(keysBefore, key)
			keysAfter = append(keysAfter, after[id])
			continue
		}
		if after[id] != key {
			t.Errorf("rank set among an epic's children moved %s outside it: rank %q -> %q", id, key, after[id])
		}
	}
	slices.Sort(keysBefore)
	slices.Sort(keysAfter)
	if !slices.Equal(keysBefore, keysAfter) {
		t.Errorf("the epic's children hold keys %v after rank set, want the keys %v they held before, reordered", keysAfter, keysBefore)
	}
}

// rankSetFromMidFrameLeadsIt pins the contract where the engines' mechanisms
// differ most: the SQL engine gives the named issues keys past the frame's top
// and leaves the rest, and the memory engine permutes the frame's positions. Two
// issues from the middle of the top level, whose children sit between them,
// lead it in the order named, the rest keep their order, nothing inside an epic
// moves, and asking again changes nothing.
func rankSetFromMidFrameLeadsIt(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	first := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", ParentID: second.ID})
	third := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("third"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	inner := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("inner"), Lane: storage.DefaultLane, Topic: "core", ParentID: third.ID})
	fourth := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("fourth"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	childKey, innerKey := mustGet(t, ctx, st, child.ID).Rank, mustGet(t, ctx, st, inner.ID).Rank

	named := []model.ID{third.ID, second.ID}
	if _, err := st.RankSet(ctx, named); err != nil {
		t.Fatalf("RankSet error = %v", err)
	}
	assertOrder(t, ctx, st, "after a set from mid-frame", third.ID, inner.ID, second.ID, child.ID, first.ID, fourth.ID)
	listed := mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	if after := mustGet(t, ctx, st, child.ID).Rank; after != childKey {
		t.Errorf("rank set among top-level issues moved a child: rank %q -> %q", childKey, after)
	}
	if after := mustGet(t, ctx, st, inner.ID).Rank; after != innerKey {
		t.Errorf("rank set among top-level issues moved a child: rank %q -> %q", innerKey, after)
	}

	settled := ranksByID(listed)
	if _, err := st.RankSet(ctx, named); err != nil {
		t.Fatalf("RankSet repeated error = %v", err)
	}
	for id, key := range ranksByID(mustList(t, ctx, st, storage.ListIssuesFilter{})) {
		if key != settled[id] {
			t.Errorf("a repeat of an order that has arrived moved %s: rank %q -> %q", id, settled[id], key)
		}
	}
}

func ranksByID(issues []model.Issue) map[model.ID]string {
	out := make(map[model.ID]string, len(issues))
	for _, issue := range issues {
		out[issue.ID] = issue.Rank
	}
	return out
}

func childrenOf(issues []model.Issue, frame map[model.ID]struct{}) []model.Issue {
	var out []model.Issue
	for _, issue := range issues {
		if _, in := frame[issue.ID]; in {
			out = append(out, issue)
		}
	}
	return out
}

// rankVerbsRefuseADeletedIssue pins that naming a trashed issue in any rank
// verb is refused, and that the refusal costs the order nothing.
//
// Rank is a position among issues that are actually listed, so a deleted issue
// has none. A verb that let one through would write a key onto a row no view
// shows, and RankSet, which rewrites its frame's slots in place, has the worst
// answer of all: its slot list counts only live members while its replacement
// list would count every representative, so a deleted one makes the second
// longer than the first and the rewrite commits the prefix that fits, dropping
// whichever live sibling owns the slots that run out. That issue then belongs
// to no position at all.
//
// The survivor assertion is the point of this case and outlives the particular
// answer: whatever a rank verb decides to do about a deleted issue, an issue
// nobody named must still be listed afterwards. [LAW:no-silent-failure]
func rankVerbsRefuseADeletedIssue(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	gone := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("gone"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	sibling := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("sibling"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	// bystander is named by nothing below. It is the issue a truncated rewrite
	// would drop, so its survival is what separates a refused write from a
	// half-applied one.
	bystander := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("bystander"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	if _, err := st.Apply(ctx, gone.ID, storage.Change{Action: model.Delete{}, Actor: "tester"}); err != nil {
		t.Fatalf("delete the child: %v", err)
	}
	bystanderRank := mustGet(t, ctx, st, bystander.ID).Rank

	// Every verb, named the same deleted issue. Listing them as values rather
	// than writing four near-identical blocks keeps a verb added later from
	// quietly skipping this case. [LAW:dataflow-not-control-flow]
	refusals := []struct {
		verb string
		call func() error
	}{
		{"RankToTop", func() error { _, err := st.RankToTop(ctx, gone.ID); return err }},
		{"RankToBottom", func() error { _, err := st.RankToBottom(ctx, gone.ID); return err }},
		{"RankAbove", func() error { _, err := st.RankAbove(ctx, gone.ID, sibling.ID); return err }},
		{"RankBelow", func() error { _, err := st.RankBelow(ctx, gone.ID, sibling.ID); return err }},
		{"RankAbove(anchor)", func() error { _, err := st.RankAbove(ctx, sibling.ID, gone.ID); return err }},
		{"RankSet", func() error { _, err := st.RankSet(ctx, []model.ID{gone.ID, sibling.ID}); return err }},
	}
	// The message is asserted whole, not merely as "some error", and compared
	// against one expectation for both engines — which is the only thing that
	// makes the parity claim testable. Containment would not do it: a substring
	// check passes straight through one engine wrapping this refusal in a prefix
	// its counterpart does not. [LAW:one-source-of-truth]
	wantRefusal := fmt.Sprintf("cannot rank deleted issue %s; restore it first", gone.ID)
	for _, r := range refusals {
		err := r.call()
		if err == nil {
			t.Errorf("%s naming the deleted issue %s succeeded; want a refusal", r.verb, gone.ID)
			continue
		}
		if err.Error() != wantRefusal {
			t.Errorf("%s refused with %q; want exactly %q", r.verb, err.Error(), wantRefusal)
		}
		assertRefused(t, err, r.verb+"(deleted issue)")
	}

	// Nothing that was not named may have moved, and nothing may have fallen out
	// of the order entirely.
	listed := mustList(t, ctx, st, storage.ListIssuesFilter{})
	found := false
	for _, issue := range listed {
		if issue.ID == bystander.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("%s is no longer listed after refused rank writes; a partial rewrite dropped it from the order", bystander.ID)
	}
	if after := mustGet(t, ctx, st, bystander.ID).Rank; after != bystanderRank {
		t.Errorf("a refused rank write moved the unnamed %s: rank %q -> %q", bystander.ID, bystanderRank, after)
	}
	assertPrecedes(t, listed, sibling.ID, bystander.ID)
}

// aContainerListsBeforeEverythingInsideIt pins what "rank order" means once
// frames nest: tree order. A container lists before everything inside it and
// its subtree lists together, whatever keys the frames around it hold.
//
// Keys are frame-local, so nothing stops a container's key from passing its
// descendants' — a container moved past an outsider crosses them, and one a
// rank set displaces crosses them without being named. The fixture builds
// both, with a grandchild under a nested epic so the rule is seen to hold at a
// second level. The outsiders are epics, the only kind the top level holds.
// Every listing is asserted whole, because a key-ordered listing puts the
// container after its own children in each of them.
func aContainerListsBeforeEverythingInsideIt(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	outer := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("outer"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	nested := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("nested epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: epic.ID})
	grandchild := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("grandchild"), Lane: storage.DefaultLane, Topic: "core", ParentID: nested.ID})
	last := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("last"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})

	// Moved: the epic's new key lies past every key its subtree holds.
	if _, err := st.RankBelow(ctx, epic.ID, last.ID); err != nil {
		t.Fatalf("RankBelow(epic, last) error = %v", err)
	}
	listed := mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertIssueIDs(t, "after the epic is moved past its own children", listed,
		[]model.ID{outer.ID, last.ID, epic.ID, child.ID, nested.ID, grandchild.ID})
	assertIssueIDs(t, "descending is the same order reversed",
		mustList(t, ctx, st, storage.ListIssuesFilter{SortBy: []storage.SortSpec{{Field: "rank", Desc: true}}}),
		[]model.ID{grandchild.ID, nested.ID, child.ID, epic.ID, last.ID, outer.ID})
	// The epic's key orders its descendants even in a listing that leaves the
	// epic out.
	assertIssueIDs(t, "a listing without the container still orders by it",
		mustList(t, ctx, st, storage.ListIssuesFilter{IDs: []model.ID{outer.ID, last.ID, child.ID, nested.ID, grandchild.ID}}),
		[]model.ID{outer.ID, last.ID, child.ID, nested.ID, grandchild.ID})

	if _, err := st.RankAbove(ctx, epic.ID, outer.ID); err != nil {
		t.Fatalf("RankAbove(epic, outer) error = %v", err)
	}
	assertOrder(t, ctx, st, "after the epic returns to the top",
		epic.ID, child.ID, nested.ID, grandchild.ID, outer.ID, last.ID)

	// Displaced: a rank set names only the outsiders, and the epic takes the
	// last of its frame's keys, past everything inside it.
	if _, err := st.RankSet(ctx, []model.ID{outer.ID, last.ID}); err != nil {
		t.Fatalf("RankSet(outer, last) error = %v", err)
	}
	listed = mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertDistinctRanks(t, listed)
	assertIssueIDs(t, "after a rank set displaces the epic past its own children", listed,
		[]model.ID{outer.ID, last.ID, epic.ID, child.ID, nested.ID, grandchild.ID})

	// A view's group of related issues follows the same rule: dependencies
	// spread over three frames list in tree order, not by their own keys.
	for _, dependency := range []model.Issue{grandchild, epic, last} {
		if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: outer.ID, DstID: dependency.ID, Type: model.RelBlockedBy, CreatedBy: "ada"}); err != nil {
			t.Fatalf("AddRelation(%s blocks-on %s) error = %v", outer.ID, dependency.ID, err)
		}
	}
	detail, err := st.GetIssueDetail(ctx, outer.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(%s) error = %v", outer.ID, err)
	}
	assertIssueIDs(t, "an issue's dependencies across frames", detail.BlockedBy,
		[]model.ID{last.ID, epic.ID, grandchild.ID})
}

// [LAW:behavior-not-structure] A refused move preserves the stored ranks,
// even when a write would leave the displayed order unchanged.
func rankIntentsResolveAcrossFrames(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	standalone := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("standalone epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})

	other := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("other"), Lane: storage.DefaultLane, Topic: "core", ParentID: standalone.ID})
	before := mustExport(t, ctx, st)
	for _, op := range []struct {
		name string
		run  func() error
	}{
		{"above", func() error { _, err := st.RankAbove(ctx, other.ID, child.ID); return err }},
		{"below", func() error { _, err := st.RankBelow(ctx, child.ID, other.ID); return err }},
		{"child and outside epic", func() error { _, err := st.RankAbove(ctx, child.ID, standalone.ID); return err }},
		{"mixed set", func() error { _, err := st.RankSet(ctx, []model.ID{standalone.ID, child.ID}); return err }},
		{"children in distinct epics", func() error { _, err := st.RankSet(ctx, []model.ID{other.ID, child.ID}); return err }},
	} {
		if err := op.run(); err == nil {
			t.Fatalf("%s moved an unnamed epic", op.name)
		}
		assertWroteNothing(t, ctx, st, before, op.name)
	}
	move, err := st.RankAbove(ctx, standalone.ID, child.ID)
	if err != nil || move.AnchorID != epic.ID {
		t.Fatalf("rank against child: %+v, %v", move, err)
	}
	assertOrder(t, ctx, st, "using the child's epic as anchor", standalone.ID, other.ID, epic.ID, child.ID)

	// An issue and its own container share no comparable frame, so there is no
	// order between them to write — and saying so beats writing one of the two
	// orders that could be meant. [LAW:no-silent-failure]
	if _, err := st.RankAbove(ctx, child.ID, epic.ID); err == nil {
		t.Error("RankAbove against its own container succeeded; want an error")
	}
	if _, err := st.RankBelow(ctx, epic.ID, child.ID); err == nil {
		t.Error("RankBelow against its own child succeeded; want an error")
	}
}

func rankSetImposesOrder(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// Three epics, so the frame they share is the top level.
	a := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("a"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	b := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("b"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	c := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("c"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})

	result, err := st.RankSet(ctx, []model.ID{c.ID, a.ID, b.ID})
	if err != nil {
		t.Fatalf("RankSet error = %v", err)
	}
	assertOrder(t, ctx, st, "after RankSet", c.ID, a.ID, b.ID)

	if !slices.Equal(result.IDs, []model.ID{c.ID, a.ID, b.ID}) {
		t.Errorf("reported order %v", result.IDs)
	}
	// Three top-level epics stack in the top-level frame, and both engines must
	// say so — the frame is what the CLI names in its summary, so a wrong one
	// there tells the reader the backlog head moved when it did not.
	if result.Frame != storage.TopLevel {
		t.Errorf("RankSet frame = %q, want the top level", result.Frame)
	}
}

// followUpsLinkBothWays pins the follow-up link as a birth fact on the row:
// a create that names the ticket it follows up reads it back, the detail of
// each side hydrates the other (the followed-up ticket on the follow-up, every
// follow-up on the ticket they follow up, in rank order), the create event
// records which ticket it was filed on, and no later field write moves it. The
// hierarchy is not consulted: the follow-up here is a sibling of the ticket it
// follows up, under the same epic, exactly as `lit followup` files it.
func followUpsLinkBothWays(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	origin := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("origin"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	first := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first follow-up"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, FollowsUp: "  " + origin.ID + "  "})
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second follow-up"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, FollowsUp: origin.ID})

	if first.FollowsUp != origin.ID {
		t.Errorf("created FollowsUp = %q, want the trimmed %q", first.FollowsUp, origin.ID)
	}
	if got := mustGet(t, ctx, st, first.ID).FollowsUp; got != origin.ID {
		t.Errorf("GetIssue FollowsUp = %q, want %q", got, origin.ID)
	}
	if got := mustGet(t, ctx, st, origin.ID).FollowsUp; got != "" {
		t.Errorf("the followed-up ticket's own FollowsUp = %q, want none", got)
	}

	detail, err := st.GetIssueDetail(ctx, first.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(follow-up) error = %v", err)
	}
	if detail.FollowsUp == nil || detail.FollowsUp.ID != origin.ID {
		t.Errorf("detail.FollowsUp = %v, want %s", detail.FollowsUp, origin.ID)
	}
	assertIssueIDs(t, "follow-ups of a follow-up", detail.FollowUps, nil)
	// The follow-up sits beside the ticket it follows up, not under it.
	if detail.Parent == nil || detail.Parent.ID != epic.ID {
		t.Errorf("detail.Parent = %v, want the epic %s", detail.Parent, epic.ID)
	}
	originDetail, err := st.GetIssueDetail(ctx, origin.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(origin) error = %v", err)
	}
	assertIssueIDs(t, "follow-ups of the origin", originDetail.FollowUps, []model.ID{first.ID, second.ID})
	if originDetail.FollowsUp != nil {
		t.Errorf("origin detail.FollowsUp = %v, want none", originDetail.FollowsUp)
	}
	assertIssueIDs(t, "children of the origin", originDetail.Children, nil)

	// The create event is the one record of the origin in history.
	events, err := st.ListEvents(ctx, first.ID)
	if err != nil {
		t.Fatalf("ListEvents(follow-up) error = %v", err)
	}
	var recorded bool
	for _, event := range events {
		for _, change := range event.Changes {
			if event.Action == "created" && change.Field == "follows_up" && change.From == "" && change.To == origin.ID.Raw() {
				recorded = true
			}
		}
	}
	if !recorded {
		t.Errorf("the create event does not record follows_up %q: %+v", origin.ID, events)
	}

	// A birth fact: a later field write leaves it where it was.
	title := "retitled follow-up"
	retitled, err := st.Apply(ctx, first.ID, storage.Change{Actor: "ada", Fields: storage.UpdateIssueInput{Title: &title}})
	if err != nil {
		t.Fatalf("Apply error = %v", err)
	}
	if retitled.Issue.FollowsUp != origin.ID {
		t.Errorf("FollowsUp after a field write = %q, want %q", retitled.Issue.FollowsUp, origin.ID)
	}

	export, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export error = %v", err)
	}
	var exported bool
	for _, issue := range export.Issues {
		if issue.ID == first.ID && issue.FollowsUp == origin.ID {
			exported = true
		}
	}
	if !exported {
		t.Errorf("export does not carry follows_up for %s", first.ID)
	}

	// The link names a ticket that exists, as a parent must; a follows_up no
	// row answers to is refused at the write, not stored and never rendered.
	_, err = st.CreateIssue(ctx, storage.CreateIssueInput{Title: storage.MustParseTitle("dangling follow-up"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, FollowsUp: "core-nope"})
	assertNotFound(t, err, "issue", "CreateIssue(FollowsUp names no issue)")
}

// closeRedirectsToCanonical pins the close payload as a whole: a redirecting
// outcome records both the resolution and the ticket the work moved to, a
// reopen clears all of it at once, and a redirect to an issue that is not
// there is refused rather than stored as a dangling pointer.
func closeRedirectsToCanonical(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	canonical := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("canonical"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	duplicate := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("duplicate"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	closed, err := st.Apply(ctx, duplicate.ID, storage.Change{
		Action: model.Close{Outcome: model.Duplicate{Of: canonical.ID.Raw()}}, Actor: "ada",
	})
	if err != nil {
		t.Fatalf("Apply close-as-duplicate error = %v", err)
	}
	if closed.Issue.StatusName() != "closed" {
		t.Errorf("State after close = %q, want closed", closed.Issue.StatusName())
	}
	// The outcome travels through the state machine into the closed leaf, so
	// both halves come back off the issue rather than out of a second write.
	if resolution := closed.Issue.ResolutionValue(); resolution == nil || *resolution != model.ResolutionDuplicate {
		t.Errorf("Resolution after close = %v, want duplicate", resolution)
	}
	if target := closed.Issue.RedirectTargetValue(); target == nil || *target != canonical.ID.Raw() {
		t.Errorf("RedirectTarget after close = %v, want %s", target, canonical.ID)
	}
	if closed.Issue.ClosedAtValue() == nil {
		t.Error("ClosedAt after close is nil; a close must record when")
	}

	reopened, err := st.Apply(ctx, duplicate.ID, storage.Change{Action: model.Reopen{}, Actor: "ada"})
	if err != nil {
		t.Fatalf("Apply reopen error = %v", err)
	}
	// Reopening clears the whole close payload together — a live issue
	// carrying a stale resolution or redirect is a state no reader could make
	// sense of.
	if reopened.Issue.ResolutionValue() != nil || reopened.Issue.RedirectTargetValue() != nil || reopened.Issue.ClosedAtValue() != nil {
		t.Errorf("reopen left a close payload: resolution=%v redirect=%v closedAt=%v",
			reopened.Issue.ResolutionValue(), reopened.Issue.RedirectTargetValue(), reopened.Issue.ClosedAtValue())
	}

	_, err = st.Apply(ctx, duplicate.ID, storage.Change{
		Action: model.Close{Outcome: model.Duplicate{Of: "no-such-issue"}}, Actor: "ada",
	})
	assertNotFound(t, err, "issue", "closing as a duplicate of a missing issue")
	if _, err := st.Apply(ctx, duplicate.ID, storage.Change{
		Action: model.Close{Outcome: model.Duplicate{Of: duplicate.ID.Raw()}}, Actor: "ada",
	}); err == nil {
		t.Error("closing an issue as a duplicate of itself succeeded; want an error")
	}
}

func commentsRoundtrip(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("discussed"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	comment, withComment, err := st.AddComment(ctx, storage.AddCommentInput{IssueID: issue.ID, Body: storagetest.CommentBody(t, "first"), CreatedBy: "ada"})
	if err != nil {
		t.Fatalf("AddComment error = %v", err)
	}
	if comment.Body != "first" || comment.CreatedBy != "ada" || comment.IssueID != issue.ID {
		t.Errorf("AddComment returned %+v, want the comment as written", comment)
	}
	// The second return is the issue as it stands after the write, so a caller
	// rendering both does not re-read for the second one.
	if withComment.ID != issue.ID {
		t.Errorf("AddComment returned issue %q, want %q", withComment.ID, issue.ID)
	}
	// A body that never passed model.ParseCommentBody is refused, not stored
	// blank: the zero value is the one body Go lets a caller build without
	// parsing, and the detail read below finds only the first comment.
	_, _, err = st.AddComment(ctx, storage.AddCommentInput{IssueID: issue.ID, CreatedBy: "ada"})
	assertRefused(t, err, "AddComment(unparsed body)")

	detail, err := st.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail error = %v", err)
	}
	if len(detail.Comments) != 1 || detail.Comments[0].ID != comment.ID {
		t.Fatalf("detail comments = %+v, want the one just added", detail.Comments)
	}

	deleted, err := st.DeleteComment(ctx, comment.ID)
	if err != nil {
		t.Fatalf("DeleteComment error = %v", err)
	}
	// Delete reports what it removed, so the deletion is describable without a
	// prior read.
	if deleted.ID != comment.ID || deleted.Body != "first" {
		t.Errorf("DeleteComment returned %+v, want the removed comment", deleted)
	}

	detail, err = st.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail after delete error = %v", err)
	}
	if len(detail.Comments) != 0 {
		t.Errorf("detail comments = %+v, want none after delete", detail.Comments)
	}

	_, err = st.DeleteComment(ctx, "no-such-comment")
	assertNotFound(t, err, "comment", "DeleteComment")
	_, err = st.DeleteComment(ctx, " \t")
	assertRefused(t, err, "DeleteComment(blank id)")

	_, _, err = st.AddComment(ctx, storage.AddCommentInput{IssueID: "no-such-issue", Body: storagetest.CommentBody(t, "x"), CreatedBy: "ada"})
	assertNotFound(t, err, "issue", "AddComment on a missing issue")
}

// aPlanReviewJudgesOneVersion holds a review to the text it judged. A review
// names a plan text by its digest: a revised plan is a different text with no
// review of its own, and a plan returned to a reviewed text is that text
// again. Both engines decide the review through storage.PlanReviewOf, so the
// refusals are held here once for both.
func aPlanReviewJudgesOneVersion(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("planned"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, Plan: "add a retry"})
	revise := func(plan string) {
		t.Helper()
		if _, err := st.Apply(ctx, issue.ID, storage.Change{Actor: "ada", Fields: storage.UpdateIssueInput{Plan: &plan}}); err != nil {
			t.Fatalf("Apply plan %q error = %v", plan, err)
		}
	}
	review := func(in storage.AddPlanReviewInput) (model.PlanReview, error) {
		t.Helper()
		in.IssueID = issue.ID
		return st.AddPlanReview(ctx, in)
	}
	first, second := string(model.DigestPlan("add a retry")), string(model.DigestPlan("remove the retry"))
	revise("remove the retry")

	// The fail is stamped after the pass recorded below it, as a review
	// merged in from another store can be, and at the pair of instants whose
	// spellings sort the other way: the reviews come back oldest first by
	// the instant, not in the order recorded nor by the stamp's text.
	clk.Pin(laterInstant)
	failed, err := review(storage.AddPlanReviewInput{Plan: first, Verdict: "fail", Laws: []string{"one-source-of-truth", "carrying-cost", "one-source-of-truth"}, CreatedBy: " grace "})
	if err != nil {
		t.Fatalf("AddPlanReview(v1 fail) error = %v", err)
	}
	if failed.IssueID != issue.ID || failed.PlanDigest != model.DigestPlan("add a retry") || failed.Verdict != model.PlanFail || failed.CreatedBy != "grace" || failed.ID == "" {
		t.Errorf("AddPlanReview(v1 fail) = %+v, want grace's fail of the text v1 holds", failed)
	}
	if want := []model.Law{"carrying-cost", "one-source-of-truth"}; !slices.Equal(failed.Laws, want) {
		t.Errorf("review laws = %v, want %v: sorted, each once", failed.Laws, want)
	}

	// What is not a review is refused before anything is recorded: a verdict
	// other than pass or fail, a law not spelled as a token, a fail citing no
	// law, a digest not spelled as one. A digest of a text the history does
	// not hold is not a version; a missing issue is not found.
	for _, refused := range []storage.AddPlanReviewInput{
		{Plan: second, Verdict: "maybe"},
		{Plan: second, Verdict: "fail", Laws: []string{"a,b"}},
		{Plan: second, Verdict: "fail"},
		{Plan: "v2", Verdict: "pass"},
	} {
		_, err = review(refused)
		assertRefused(t, err, fmt.Sprintf("AddPlanReview(%+v)", refused))
	}
	unheld := model.DigestPlan("a text the plan never held")
	_, err = review(storage.AddPlanReviewInput{Plan: string(unheld), Verdict: "pass", CreatedBy: "grace"})
	var missing storage.PlanDigestNotFoundError
	if !errors.As(err, &missing) || missing.IssueID != issue.ID || missing.Digest != unheld {
		t.Errorf("AddPlanReview(unheld digest) error = %v, want PlanDigestNotFoundError naming that digest", err)
	}
	_, err = st.AddPlanReview(ctx, storage.AddPlanReviewInput{IssueID: "no-such-issue", Plan: first, Verdict: "pass"})
	assertNotFound(t, err, "issue", "AddPlanReview on a missing issue")

	clk.Pin(earlierInstant)
	passed, err := review(storage.AddPlanReviewInput{Plan: " " + second + " ", Verdict: "pass", CreatedBy: "grace"})
	if err != nil {
		t.Fatalf("AddPlanReview(v2 pass) error = %v", err)
	}
	if passed.PlanDigest != model.DigestPlan("remove the retry") || len(passed.Laws) != 0 {
		t.Errorf("AddPlanReview(v2 pass) = %+v, want a pass of the text v2 holds, citing nothing", passed)
	}
	// The returned review is the caller's to keep: writing through it does
	// not reach the stored one.
	failed.Laws[0] = "rewritten"

	judging := func(plan string) []model.ID {
		t.Helper()
		detail, err := st.GetIssueDetail(ctx, issue.ID)
		if err != nil {
			t.Fatalf("GetIssueDetail error = %v", err)
		}
		if detail.Issue.Plan != plan {
			t.Fatalf("detail plan = %q, want %q", detail.Issue.Plan, plan)
		}
		if len(detail.PlanReviews) != 2 || detail.PlanReviews[0].ID != passed.ID || detail.PlanReviews[1].ID != failed.ID {
			t.Fatalf("detail plan reviews = %+v, want the pass then the fail, oldest first", detail.PlanReviews)
		}
		listed, err := st.ListPlanReviews(ctx, issue.ID)
		if err != nil {
			t.Fatalf("ListPlanReviews error = %v", err)
		}
		if len(listed) != 2 || listed[0].ID != passed.ID || listed[1].ID != failed.ID {
			t.Fatalf("ListPlanReviews = %+v, want the pass then the fail, oldest first", listed)
		}
		if want := []model.Law{"carrying-cost", "one-source-of-truth"}; !slices.Equal(detail.PlanReviews[1].Laws, want) {
			t.Fatalf("stored fail's laws = %v, want %v: unchanged by a write through the review AddPlanReview returned", detail.PlanReviews[1].Laws, want)
		}
		var ids []model.ID
		for _, r := range detail.PlanReviews {
			if r.Judges(detail.Issue.Plan) {
				ids = append(ids, r.ID)
			}
		}
		return ids
	}
	if got := judging("remove the retry"); !slices.Equal(got, []model.ID{passed.ID}) {
		t.Errorf("reviews of the current plan = %v, want only the pass of v2", got)
	}
	revise("remove the retry and its flag")
	if got := judging("remove the retry and its flag"); len(got) != 0 {
		t.Errorf("reviews of a revised plan = %v, want none: a verdict on one text says nothing about another", got)
	}
	revise("add a retry")
	if got := judging("add a retry"); !slices.Equal(got, []model.ID{failed.ID}) {
		t.Errorf("reviews of a plan returned to v1's text = %v, want the fail of v1", got)
	}

	export := mustExport(t, ctx, st)
	if len(export.PlanReviews) != 2 || export.PlanReviews[0].ID != passed.ID || export.PlanReviews[1].ID != failed.ID {
		t.Errorf("export plan reviews = %+v, want both, oldest first", export.PlanReviews)
	}
}

func labelsRoundtrip(t *testing.T, ctx context.Context, st storage.Store, _ *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("tagged"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	labelRows := func() []model.Label {
		var rows []model.Label
		for _, label := range mustExport(t, ctx, st).Labels {
			if label.IssueID == issue.ID {
				rows = append(rows, label)
			}
		}
		return rows
	}

	// A label verb is an edit of the labels field: the change it returns holds
	// the resulting set, and history holds one labels row by its actor, so
	// `lit history` and undo see it as they see any edit.
	step := func(what string, plan storage.ChangePlan, wantLabels []string, want []model.FieldChange) {
		t.Helper()
		before, err := st.ListEvents(ctx, issue.ID)
		if err != nil {
			t.Fatalf("ListEvents before %s error = %v", what, err)
		}
		applied, err := st.Apply(ctx, issue.ID, plan)
		if err != nil {
			t.Fatalf("%s error = %v", what, err)
		}
		assertStrings(t, what+" labels", model.RawTexts(applied.Issue.Labels), wantLabels)
		events, err := st.ListEvents(ctx, issue.ID)
		if err != nil {
			t.Fatalf("ListEvents after %s error = %v", what, err)
		}
		var got []model.FieldChange
		var actors []string
		for _, event := range events[len(before):] {
			got = append(got, event.Changes...)
			actors = append(actors, event.Actor.Raw())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s recorded %v, want %v", what, got, want)
		}
		if len(want) > 0 && !slices.Equal(actors, []string{"ada"}) {
			t.Errorf("%s recorded by %v, want ada", what, actors)
		}
	}
	step("adding zeta", storage.AddLabel{Name: "zeta", Actor: "ada"}, []string{"zeta"},
		[]model.FieldChange{{Field: "labels", From: "", To: "zeta"}})
	zeta := labelRows()
	// The set is ordered by name, not by when each label arrived.
	step("adding alpha", storage.AddLabel{Name: "alpha", Actor: "ada"}, []string{"alpha", "zeta"},
		[]model.FieldChange{{Field: "labels", From: "zeta", To: "alpha,zeta"}})
	// Adding a label twice is the same end state, not an error: the caller
	// asked for the label to be present, and it is. Nothing moved, so nothing
	// is recorded.
	step("a duplicate add", storage.AddLabel{Name: "alpha", Actor: "ada"}, []string{"alpha", "zeta"}, nil)
	step("removing alpha", storage.RemoveLabel{Name: "alpha", Actor: "ada"}, []string{"zeta"},
		[]model.FieldChange{{Field: "labels", From: "alpha,zeta", To: "zeta"}})

	// A label the edits did not add or remove keeps its row: zeta is still
	// the row its own add wrote, author and instant included.
	if rows := labelRows(); !reflect.DeepEqual(rows, zeta) {
		t.Errorf("label rows after the edits = %+v, want zeta's row as its add wrote it, %+v", rows, zeta)
	}

	// Removing what was never there is not a silent success — nothing was
	// removed, and saying otherwise would be an answer-shaped void.
	before := mustExport(t, ctx, st)
	_, err := st.Apply(ctx, issue.ID, storage.RemoveLabel{Name: "alpha", Actor: "ada"})
	assertNotFound(t, err, "label", "RemoveLabel of an absent label")
	assertWroteNothing(t, ctx, st, before, "RemoveLabel of an absent label")

	_, err = st.Apply(ctx, "no-such-issue", storage.AddLabel{Name: "x", Actor: "ada"})
	assertNotFound(t, err, "issue", "AddLabel on a missing issue")
}

func relationsRoundtrip(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// The dependency lives in another epic: between two leaves of one epic,
	// rank orders the work and a blocked-by edge is refused.
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	upstream := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("upstream epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	dependent := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("dependent"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	dependency := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("dependency"), Lane: storage.DefaultLane, Topic: "core", ParentID: upstream.ID})
	peer := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("peer"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	rel, err := st.AddRelation(ctx, storage.AddRelationInput{
		SrcID: dependent.ID, DstID: dependency.ID, Type: model.RelBlockedBy, CreatedBy: "ada",
	})
	if err != nil {
		t.Fatalf("AddRelation blocks error = %v", err)
	}
	// The direction convention is contract: src is the dependent, dst is the
	// dependency. Two engines that disagreed here would disagree about which
	// work is ready.
	if rel.SrcID != dependent.ID || rel.DstID != dependency.ID {
		t.Errorf("AddRelation returned %+v, want src=dependent dst=dependency", rel)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{
		SrcID: dependent.ID, DstID: peer.ID, Type: model.RelRelatedTo, CreatedBy: "ada",
	}); err != nil {
		t.Fatalf("AddRelation related-to error = %v", err)
	}
	// Adding an edge the graph already holds is answered, not faulted: the
	// edge asked for is in place, so every engine returns the contract's
	// satisfied answer naming it, for every type. related-to is undirected, so
	// naming its ends against the stored order asks for the same edge, and the
	// answer names the stored order. parent-child is single-valued, and its
	// repeat is answered the same way rather than replaced by itself. The
	// count below proves no repeat wrote a second row.
	low, high := model.RelRelatedTo.CanonicalEndpoints(dependent.ID, peer.ID)
	for _, repeat := range []storage.AddRelationInput{
		{SrcID: dependent.ID, DstID: dependency.ID, Type: model.RelBlockedBy, CreatedBy: "ada"},
		{SrcID: high, DstID: low, Type: model.RelRelatedTo, CreatedBy: "ada"},
		{SrcID: dependent.ID, DstID: epic.ID, Type: model.RelParentChild, CreatedBy: "ada"},
	} {
		_, err := st.AddRelation(ctx, repeat)
		var exists storage.RelationExistsError
		if !errors.As(err, &exists) {
			t.Fatalf("AddRelation(%+v) again error = %v, want storage.RelationExistsError", repeat, err)
		}
		wantSrc, wantDst := repeat.Type.CanonicalEndpoints(repeat.SrcID, repeat.DstID)
		if exists != (storage.RelationExistsError{SrcID: wantSrc, DstID: wantDst, Type: repeat.Type}) || !exists.Satisfied() {
			t.Errorf("AddRelation(%+v) again = %+v, want the satisfied answer naming %s->%s", repeat, exists, wantSrc, wantDst)
		}
	}
	// SetParent is the other door onto the same write, so it gets the same answer.
	_, err = st.SetParent(ctx, storage.SetParentInput{ChildID: dependent.ID, ParentID: epic.ID, CreatedBy: "ada"})
	if want := (storage.RelationExistsError{SrcID: dependent.ID, DstID: epic.ID, Type: model.RelParentChild}); !errors.Is(err, want) {
		t.Errorf("SetParent(%s under the epic it is already under) error = %v, want %+v", dependent.ID, err, want)
	}

	all, err := st.ListRelationsForIssue(ctx, dependent.ID)
	if err != nil {
		t.Fatalf("ListRelationsForIssue error = %v", err)
	}
	// Both edges just written, plus the parent edge the dependent was born
	// with: naming no type narrows nothing.
	if len(all) != 3 {
		t.Errorf("ListRelationsForIssue returned %d edges, want the two written and the parent edge", len(all))
	}

	// The variadic types argument narrows rather than switching behavior:
	// naming no type means "every type", never "no types".
	blocks, err := st.ListRelationsForIssue(ctx, dependent.ID, model.RelBlockedBy)
	if err != nil {
		t.Fatalf("ListRelationsForIssue(blocks) error = %v", err)
	}
	if len(blocks) != 1 || blocks[0].Type != model.RelBlockedBy {
		t.Errorf("filtered edges = %+v, want the one blocked-by edge", blocks)
	}

	// Edges are read from either end — the dependency sees its dependent.
	fromOtherEnd, err := st.ListRelationsForIssue(ctx, dependency.ID, model.RelBlockedBy)
	if err != nil {
		t.Fatalf("ListRelationsForIssue from the dependency error = %v", err)
	}
	if len(fromOtherEnd) != 1 {
		t.Errorf("edges at the dependency = %+v, want the one blocked-by edge", fromOtherEnd)
	}

	if err := st.RemoveRelation(ctx, dependent.ID, dependency.ID, model.RelBlockedBy); err != nil {
		t.Fatalf("RemoveRelation error = %v", err)
	}
	err = st.RemoveRelation(ctx, dependent.ID, dependency.ID, model.RelBlockedBy)
	assertNotFound(t, err, "relation", "RemoveRelation of an absent edge")

	// related-to is symmetric, so an issue cannot be related to itself.
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{
		SrcID: peer.ID, DstID: peer.ID, Type: model.RelRelatedTo, CreatedBy: "ada",
	}); err == nil {
		t.Error("AddRelation related-to self succeeded; want an error")
	}
}

func relationsBatchBucketsEdges(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	// The dependency lives in another epic, so the epic under test holds the
	// one child its bucket is asserted to.
	other := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("other epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	dependency := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("dependency"), Lane: storage.DefaultLane, Topic: "core", ParentID: other.ID})
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{
		SrcID: child.ID, DstID: dependency.ID, Type: model.RelBlockedBy, CreatedBy: "ada",
	}); err != nil {
		t.Fatalf("AddRelation error = %v", err)
	}

	byID, err := st.GetRelationsByIDs(ctx, []model.ID{epic.ID, child.ID, dependency.ID})
	if err != nil {
		t.Fatalf("GetRelationsByIDs error = %v", err)
	}
	if len(byID) != 3 {
		t.Fatalf("GetRelationsByIDs returned %d entries, want 3", len(byID))
	}

	childEdges := byID[child.ID]
	if childEdges.Parent == nil || childEdges.Parent.ID != epic.ID {
		t.Errorf("child Parent = %+v, want the epic", childEdges.Parent)
	}
	assertIssueIDs(t, "child BlockedBy", childEdges.BlockedBy, []model.ID{dependency.ID})

	assertIssueIDs(t, "epic Children", byID[epic.ID].Children, []model.ID{child.ID})

	// BlockedBy and Blocks are the two readings of one edge set, which is why
	// the dependency sees the child under Blocks without a second row existing.
	assertIssueIDs(t, "dependency Blocks", byID[dependency.ID].Blocks, []model.ID{child.ID})

	// An id nobody asked about is simply not in the map; asking about none is
	// an empty result, not an error.
	empty, err := st.GetRelationsByIDs(ctx, nil)
	if err != nil {
		t.Fatalf("GetRelationsByIDs(nil) error = %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("GetRelationsByIDs(nil) = %+v, want empty", empty)
	}
}

// ParentByChild answers for every issue under a parent, whatever the retention
// state at either end, and for nothing else: a blocked-by edge is not
// parentage, and a top-level epic has no entry.
func parentByChildMapsEveryChild(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	nested := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("nested"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: epic.ID})
	live := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("live"), Lane: storage.DefaultLane, Topic: "core", ParentID: nested.ID})
	shelved := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("shelved epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: epic.ID})
	archived := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("archived"), Lane: storage.DefaultLane, Topic: "core", ParentID: shelved.ID})
	gone := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("gone epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: epic.ID})
	deleted := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("deleted"), Lane: storage.DefaultLane, Topic: "core", ParentID: gone.ID})
	for _, step := range []struct {
		id     model.ID
		action model.Action
	}{{archived.ID, model.Archive{}}, {shelved.ID, model.Archive{}}, {deleted.ID, model.Delete{}}, {gone.ID, model.Delete{}}} {
		if _, err := st.Apply(ctx, step.id, storage.Change{Action: step.action, Actor: "ada"}); err != nil {
			t.Fatalf("Apply(%s, %T) error = %v", step.id, step.action, err)
		}
	}
	other := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("other epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	dependency := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("dependency"), Lane: storage.DefaultLane, Topic: "core", ParentID: other.ID})
	mustBlock(t, ctx, st, live.ID, dependency.ID)

	got, err := st.ParentByChild(ctx)
	if err != nil {
		t.Fatalf("ParentByChild error = %v", err)
	}
	want := map[model.ID]model.ID{
		nested.ID: epic.ID, live.ID: nested.ID, shelved.ID: epic.ID, archived.ID: shelved.ID,
		gone.ID: epic.ID, deleted.ID: gone.ID, dependency.ID: other.ID,
	}
	if !maps.Equal(got, want) {
		t.Errorf("ParentByChild = %v, want %v", got, want)
	}
}

// A dependency is ranked below the work waiting on it when tree order lists
// it after that work — read through the epics that hold them, never by
// comparing the two issues' own keys across frames. The two epics are filed
// one way and listed the other, so the order each task was filed in is not
// the order its epic lists in. A third epic, ranked above both, holds a
// dependency that lists first.
func rankInversionsReadTreeOrder(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	early := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("early"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	late := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("late"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	lateTask := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("late task"), Lane: storage.DefaultLane, Topic: "core", ParentID: late.ID})
	earlyTask := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("early task"), Lane: storage.DefaultLane, Topic: "core", ParentID: early.ID})
	top := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("top"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	topTask := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("top task"), Lane: storage.DefaultLane, Topic: "core", ParentID: top.ID})
	for _, id := range []model.ID{late.ID, top.ID} {
		if _, err := st.RankToTop(ctx, id); err != nil {
			t.Fatalf("RankToTop(%s) error = %v", id, err)
		}
	}
	mustBlock(t, ctx, st, lateTask.ID, earlyTask.ID)
	mustBlock(t, ctx, st, earlyTask.ID, topTask.ID)
	listed := mustListIDs(t, ctx, st, []model.ID{top.ID, topTask.ID, late.ID, lateTask.ID, early.ID, earlyTask.ID})
	order, err := st.DependencyOrder(ctx)
	if err != nil {
		t.Fatalf("DependencyOrder error = %v", err)
	}
	if !order.Inverted(listed[lateTask.ID], listed[earlyTask.ID]) {
		t.Errorf("Inverted(%s blocked by %s) = false, want true: its dependency's epic lists after its own", lateTask.ID, earlyTask.ID)
	}
	if order.Inverted(listed[earlyTask.ID], listed[topTask.ID]) {
		t.Errorf("Inverted(%s blocked by %s) = true, want false: its dependency's epic lists first", earlyTask.ID, topTask.ID)
	}
}

// Two epics whose live tasks wait on each other's both ways are interleaved:
// no order of the two epics lists every dependency first, so neither edge is a
// rank inversion and the repair has nothing between them to satisfy. Closing
// the task one way round ends it, because only live work is ordered.
func interleavedEpicsHoldNoRankInversion(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	first := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	later := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("later"), Lane: storage.DefaultLane, Topic: "core", ParentID: first.ID})
	base := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("base"), Lane: storage.DefaultLane, Topic: "core", ParentID: first.ID})
	middle := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("middle"), Lane: storage.DefaultLane, Topic: "core", ParentID: second.ID})
	mustBlock(t, ctx, st, later.ID, middle.ID)
	mustBlock(t, ctx, st, middle.ID, base.ID)
	listed := mustListIDs(t, ctx, st, []model.ID{first.ID, later.ID, base.ID, second.ID, middle.ID})
	order, err := st.DependencyOrder(ctx)
	if err != nil {
		t.Fatalf("DependencyOrder error = %v", err)
	}
	epics := []model.ID{first.ID, second.ID}
	slices.Sort(epics)
	if got := order.Interleaved(); !slices.EqualFunc(got, [][]model.ID{epics}, slices.Equal) {
		t.Errorf("Interleaved() = %v, want [%v]", got, epics)
	}
	for _, edge := range [][2]model.ID{{later.ID, middle.ID}, {middle.ID, base.ID}} {
		if order.Inverted(listed[edge[0]], listed[edge[1]]) {
			t.Errorf("Inverted(%s blocked by %s) = true, want false: the epics are interleaved", edge[0], edge[1])
		}
	}
	if got := order.Constraints(); len(got) != 0 {
		t.Errorf("Constraints() = %v, want none: both lifted edges lie inside the group", got)
	}

	if _, err := st.Apply(ctx, base.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply start error = %v", err)
	}
	if _, err := st.Apply(ctx, base.ID, storage.Change{Action: model.Done{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply done error = %v", err)
	}
	order, err = st.DependencyOrder(ctx)
	if err != nil {
		t.Fatalf("DependencyOrder after done error = %v", err)
	}
	if got := order.Interleaved(); len(got) != 0 {
		t.Errorf("Interleaved() after %s is done = %v, want none: only live work is ordered", base.ID, got)
	}
	if !order.Inverted(listed[later.ID], listed[middle.ID]) {
		t.Errorf("Inverted(%s blocked by %s) after %s is done = false, want true: %s lists after %s", later.ID, middle.ID, base.ID, second.ID, first.ID)
	}
}

// mustBlock records dependent blocked by dependency.
func mustBlock(t *testing.T, ctx context.Context, st storage.Store, dependent, dependency model.ID) {
	t.Helper()
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: dependent, DstID: dependency, Type: model.RelBlockedBy, CreatedBy: "ada"}); err != nil {
		t.Fatalf("AddRelation(%s blocked by %s) error = %v", dependent, dependency, err)
	}
}

// mustListIDs lists every issue, asserts the listing is want, and returns the
// listed issues by id.
func mustListIDs(t *testing.T, ctx context.Context, st storage.Store, want []model.ID) map[model.ID]model.Issue {
	t.Helper()
	listed, err := st.ListIssues(ctx, storage.ListIssuesFilter{})
	if err != nil {
		t.Fatalf("ListIssues error = %v", err)
	}
	assertIssueIDs(t, "listing", listed, want)
	byID := make(map[model.ID]model.Issue, len(listed))
	for _, issue := range listed {
		byID[issue.ID] = issue
	}
	return byID
}

func parentWiring(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	other := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("other epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	// The child is itself an epic: a leaf cannot be detached, and the clearing
	// half of this case is about the edge, not the child's kind.
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})

	if _, err := st.SetParent(ctx, storage.SetParentInput{ChildID: child.ID, ParentID: epic.ID, CreatedBy: "ada"}); err != nil {
		t.Fatalf("SetParent error = %v", err)
	}
	assertIssueIDs(t, "children of the epic", mustChildren(t, ctx, st, epic.ID), []model.ID{child.ID})

	// An issue has at most one parent, so reparenting replaces rather than
	// adds: the old parent loses the child in the same act.
	if _, err := st.SetParent(ctx, storage.SetParentInput{ChildID: child.ID, ParentID: other.ID, CreatedBy: "ada"}); err != nil {
		t.Fatalf("SetParent reparent error = %v", err)
	}
	assertIssueIDs(t, "children of the old epic", mustChildren(t, ctx, st, epic.ID), nil)
	assertIssueIDs(t, "children of the new epic", mustChildren(t, ctx, st, other.ID), []model.ID{child.ID})

	if err := st.ClearParent(ctx, child.ID); err != nil {
		t.Fatalf("ClearParent error = %v", err)
	}
	assertIssueIDs(t, "children after clearing", mustChildren(t, ctx, st, other.ID), nil)

	// Clearing a parent that is not there is the state asked for, and says so.
	err := st.ClearParent(ctx, child.ID)
	assertParentAbsent(t, err, child.ID, "ClearParent of a parentless child")

	if _, err := st.SetParent(ctx, storage.SetParentInput{ChildID: child.ID, ParentID: child.ID}); err == nil {
		t.Error("SetParent to itself succeeded; want an error")
	}
	_, err = st.SetParent(ctx, storage.SetParentInput{ChildID: child.ID, ParentID: "no-such-issue"})
	assertNotFound(t, err, "issue", "SetParent under a missing parent")
}

// anImportFileThatBreaksARuleIsRefusedWhole pins that every rule an import
// file can break is a ValidationError, in both formats and whatever the rule:
// the file is what is wrong, so the same file is refused the same way on every
// run, and a caller tells that from a fault by the type alone. A refused file
// writes nothing, whether the rule is judged before the first write or needs a
// read the write makes.
func anImportFileThatBreaksARuleIsRefusedWhole(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	existing := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("existing"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	mover := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("mover"), Lane: storage.DefaultLane, Topic: "core", ParentID: existing.ID})
	crosser := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("crosser"), Lane: storage.DefaultLane, Topic: "core", ParentID: existing.ID})
	before := mustExport(t, ctx, st)
	title, topic, epicType, taskType, shortTopic, blank, renamed, top := "imported", "core", "epic", "task", "x", " ", "renamed", "top"
	commaLabel := []string{"a,b"}
	commaAssignee := "Doe, J"
	lands := storage.ImportTreeSpec{LocalID: "e", Title: "lands", IssueType: "epic", Topic: "core"}
	tree := func(specs ...storage.ImportTreeSpec) func() error {
		return func() error { _, err := st.ImportTree(ctx, prefix, "", specs); return err }
	}
	bulk := func(specs ...storage.BulkIssueSpec) func() error {
		return func() error { _, err := st.BulkApply(ctx, prefix, "ada", specs); return err }
	}
	epic := func(localID, blockedBy string) storage.BulkIssueSpec {
		spec := storage.BulkIssueSpec{LocalID: localID, Title: &title, Topic: &topic, IssueType: &epicType}
		if blockedBy != "" {
			spec.BlockedBy = ptr([]string{blockedBy})
		}
		return spec
	}
	for _, imp := range []struct {
		what string
		do   func() error
	}{
		{"ImportTree(no specs)", tree()},
		{"ImportTree(a spec missing its title)", tree(storage.ImportTreeSpec{LocalID: "a", IssueType: "epic", Topic: "core"})},
		{"ImportTree(a spec missing its topic, after one that would land)", tree(lands,
			storage.ImportTreeSpec{LocalID: "a", Title: "no topic", IssueType: "epic"},
		)},
		{"ImportTree(a topic too short to be one, after one that would land)", tree(lands,
			storage.ImportTreeSpec{LocalID: "a", Title: "short topic", IssueType: "epic", Topic: shortTopic},
		)},
		{"ImportTree(a label the create refuses, after one that would land)", tree(lands,
			storage.ImportTreeSpec{LocalID: "a", Title: "comma label", IssueType: "epic", Topic: "core", Labels: commaLabel},
		)},
		{"ImportTree(an assignee the create refuses, after one that would land)", tree(lands,
			storage.ImportTreeSpec{LocalID: "a", Title: "comma assignee", IssueType: "epic", Topic: "core", Assignee: commaAssignee},
		)},
		{"ImportTree(a duplicate local_id)", tree(
			storage.ImportTreeSpec{LocalID: "a", Title: "one", IssueType: "epic", Topic: "core"},
			storage.ImportTreeSpec{LocalID: "a", Title: "two", IssueType: "epic", Topic: "core"},
		)},
		{"ImportTree(a parent no spec names)", tree(storage.ImportTreeSpec{LocalID: "a", Title: "t", IssueType: "task", Topic: "core", Parent: "nowhere"})},
		{"ImportTree(a blocked_by cycle)", tree(
			storage.ImportTreeSpec{LocalID: "a", Title: "a", IssueType: "epic", Topic: "core", BlockedBy: []string{"b"}},
			storage.ImportTreeSpec{LocalID: "b", Title: "b", IssueType: "epic", Topic: "core", BlockedBy: []string{"a"}},
		)},
		{"ImportTree(a blocked_by naming one record twice)", tree(lands,
			storage.ImportTreeSpec{LocalID: "b", Title: "b", IssueType: "epic", Topic: "core", BlockedBy: []string{"e", "e"}},
		)},
		{"ImportTree(a task blocked by the epic it sits under)", tree(lands,
			storage.ImportTreeSpec{LocalID: "t", Title: "t", IssueType: "task", Topic: "core", Parent: "e", BlockedBy: []string{"e"}},
		)},
		{"ImportTree(a task blocked by an epic two levels above it)", tree(lands,
			storage.ImportTreeSpec{LocalID: "s", Title: "s", IssueType: "epic", Topic: "core", Parent: "e"},
			storage.ImportTreeSpec{LocalID: "t", Title: "t", IssueType: "task", Topic: "core", Parent: "s", BlockedBy: []string{"e"}},
		)},
		{"ImportTree(a task blocked by a task beside it under one epic)", tree(lands,
			storage.ImportTreeSpec{LocalID: "a", Title: "a", IssueType: "task", Topic: "core", Parent: "e"},
			storage.ImportTreeSpec{LocalID: "b", Title: "b", IssueType: "task", Topic: "core", Parent: "e", BlockedBy: []string{"a"}},
		)},
		{"BulkApply(no documents)", bulk()},
		{"BulkApply(a create missing its topic)", bulk(storage.BulkIssueSpec{Title: &title, IssueType: &epicType})},
		{"BulkApply(a topic too short to be one, after a create that would land)", bulk(epic("e", ""),
			storage.BulkIssueSpec{Title: &title, Topic: &shortTopic, IssueType: &epicType})},
		{"BulkApply(a label the create refuses, after a create that would land)", bulk(epic("e", ""),
			storage.BulkIssueSpec{Title: &title, Topic: &topic, IssueType: &epicType, Labels: &commaLabel})},
		{"BulkApply(an update that empties a title, after a create that would land)", bulk(epic("e", ""),
			storage.BulkIssueSpec{ID: existing.ID.Raw(), Title: &blank})},
		{"BulkApply(an update with a label the update refuses, after a create that would land)", bulk(epic("e", ""),
			storage.BulkIssueSpec{ID: existing.ID.Raw(), Labels: &commaLabel})},
		{"BulkApply(an assignee the create refuses, after a create that would land)", bulk(epic("e", ""),
			storage.BulkIssueSpec{Title: &title, Topic: &topic, IssueType: &epicType, Assignee: &commaAssignee})},
		{"BulkApply(an update with an assignee the update refuses, after a create that would land)", bulk(epic("e", ""),
			storage.BulkIssueSpec{ID: existing.ID.Raw(), Assignee: &commaAssignee})},
		{"BulkApply(a duplicate local_id)", bulk(epic("a", ""), epic("a", ""))},
		{"BulkApply(a blocked_by cycle)", bulk(epic("a", "b"), epic("b", "a"))},
		{"BulkApply(a blocked_by naming one existing issue twice)", bulk(
			storage.BulkIssueSpec{Title: &title, Topic: &topic, IssueType: &epicType, BlockedBy: ptr(model.RawIDs([]model.ID{existing.ID, existing.ID}))})},
		{"BulkApply(a task with no local_id blocked by the epic it sits under)", bulk(epic("e", ""),
			storage.BulkIssueSpec{Title: &title, Topic: &topic, IssueType: &taskType, Parent: ptr("e"), BlockedBy: ptr([]string{"e"})})},
		{"BulkApply(a task blocked by a task beside it under one epic)", bulk(epic("e", ""),
			storage.BulkIssueSpec{LocalID: "a", Title: &title, Topic: &topic, IssueType: &taskType, Parent: ptr("e")},
			storage.BulkIssueSpec{Title: &title, Topic: &topic, IssueType: &taskType, Parent: ptr("e"), BlockedBy: ptr([]string{"a"})})},
		{"BulkApply(an update, then a task blocked by a task beside it under an existing epic)", bulk(
			storage.BulkIssueSpec{ID: existing.ID.Raw(), Title: &renamed},
			storage.BulkIssueSpec{LocalID: "a", Title: &title, Topic: &topic, IssueType: &taskType, Parent: ptr(existing.ID.Raw())},
			storage.BulkIssueSpec{Title: &title, Topic: &topic, IssueType: &taskType, Parent: ptr(existing.ID.Raw()), BlockedBy: ptr([]string{"a"})})},
		// Whether a task may become an epic is read off the issue it names, so
		// only the update's own write can judge it, after the create, the
		// reparent, the ordering and the update ahead of it.
		{"BulkApply(a create, a reparent under it with rank: top and an update, then a leaf turned epic)", bulk(epic("e", ""),
			storage.BulkIssueSpec{ID: mover.ID.Raw(), Parent: ptr("e"), Rank: &top},
			storage.BulkIssueSpec{ID: existing.ID.Raw(), Title: &renamed},
			storage.BulkIssueSpec{ID: crosser.ID.Raw(), IssueType: &epicType})},
	} {
		// The file breaks a field rule or an edge rule, so the refusal is any
		// Refusal, not one type.
		var refused model.Refusal
		if err := imp.do(); !errors.As(err, &refused) {
			t.Errorf("%s error = %v, want a model.Refusal", imp.what, err)
		}
		assertWroteNothing(t, ctx, st, before, imp.what)
	}
}

// anImportFileRefusedAtAWriteWritesNothing: a file the gate admits can still
// be refused at a write the gate could not judge — a parent or blocked_by
// naming a real id that names no issue, an update naming no issue, or an
// ordering RankSet refuses. Whatever the file wrote before that write, the
// refusal leaves the store as it found it: no create left behind as a deleted
// issue, no reparent, edge or rank key kept, no update landed, and a result
// that reports nothing written.
func anImportFileRefusedAtAWriteWritesNothing(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	existing := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("existing"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	home := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("home"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	mover := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("mover"), Lane: storage.DefaultLane, Topic: "core", ParentID: home.ID})
	mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("mover's sibling"), Lane: storage.DefaultLane, Topic: "core", ParentID: home.ID})
	nested := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("nested"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: home.ID})
	blocked := tasksInEpicsOfTheirOwn(t, ctx, st, 3)
	mustBlock(t, ctx, st, blocked[0], blocked[1])
	title, topic, epicType, taskType, renamed, top := "imported", "core", "epic", "task", "renamed", "top"
	update := storage.BulkIssueSpec{ID: existing.ID.Raw(), Title: &renamed}
	for _, file := range []struct {
		what  string
		specs []storage.BulkIssueSpec
	}{
		{"an epic, then a task under a parent that names no issue", []storage.BulkIssueSpec{
			{LocalID: "e", Title: &title, Topic: &topic, IssueType: &epicType},
			{Title: &title, Topic: &topic, IssueType: &taskType, Parent: ptr("nowhere-1")}}},
		{"an update, then an epic blocked by an issue that does not exist", []storage.BulkIssueSpec{update,
			{LocalID: "e", Title: &title, Topic: &topic, IssueType: &epicType, BlockedBy: ptr([]string{"no-such-issue"})}}},
		{"an update, then an epic and its own task, both rank: top", []storage.BulkIssueSpec{update,
			{LocalID: "e", Title: &title, Topic: &topic, IssueType: &epicType, Rank: &top},
			{Title: &title, Topic: &topic, IssueType: &taskType, Parent: ptr("e"), Rank: &top}}},
		{"a create and a reparent leave ranked children in different epics", []storage.BulkIssueSpec{
			{LocalID: "e", Title: &title, Topic: &topic, IssueType: &epicType},
			{ID: mover.ID.Raw(), Parent: ptr("e"), Rank: &top},
			{ID: nested.ID.Raw(), Rank: &top}, update}},
		{"an epic, an issue moved under it with rank: top and an update, then an update of an issue that does not exist", []storage.BulkIssueSpec{
			{LocalID: "e", Title: &title, Topic: &topic, IssueType: &epicType},
			{ID: mover.ID.Raw(), Parent: ptr("e"), Rank: &top},
			update,
			{ID: "no-such-issue", Title: &renamed}}},
		{"an epic's parent cleared and a blocked_by set replaced, then an update of an issue that does not exist", []storage.BulkIssueSpec{
			{ID: nested.ID.Raw(), Parent: ptr("")},
			{ID: blocked[0].Raw(), BlockedBy: blockedBy(blocked[2])},
			{ID: "no-such-issue", Title: &renamed}}},
	} {
		before := mustExport(t, ctx, st)
		result, err := st.BulkApply(ctx, prefix, "ada", file.specs)
		if err == nil {
			t.Fatalf("BulkApply(%s) succeeded; want the write it cannot make refused", file.what)
		}
		if !reflect.DeepEqual(result, storage.BulkApplyResult{}) {
			t.Errorf("BulkApply(%s) result = %+v, want the zero result: the refused file wrote nothing", file.what, result)
		}
		assertWroteNothing(t, ctx, st, before, "BulkApply("+file.what+")")
	}
}

// everyTicketLivesInsideAContainer pins containment, the rule the hierarchy
// obeys: a leaf always has a parent, and every parent is an epic. Each write
// that could break it is tried, through every door onto that write, and the
// assertion after each refusal is on the stored shape — a write that errored
// and still landed would pass an error-only check while leaving the state
// this case forbids.
func everyTicketLivesInsideAContainer(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	leaf := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("leaf"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	nested := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("nested epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: epic.ID})

	// A leaf is never created outside an epic, whatever its type. The refusal
	// is a validation refusal, not a not-found: nothing was looked up.
	for _, leafType := range []model.IssueType{model.TypeTask, model.TypeBug, model.TypeFeature, model.TypeChore} {
		_, err := st.CreateIssue(ctx, storage.CreateIssueInput{Title: storage.MustParseTitle("loose"), Lane: storage.DefaultLane, Topic: "core", IssueType: leafType, Prefix: prefix})
		var refused model.ValidationError
		if !errors.As(err, &refused) {
			t.Errorf("CreateIssue(%s with no parent) error = %v; want a ValidationError", leafType, err)
		}
	}
	// The default type is a leaf, so an input that states no type is refused
	// the same way.
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Title: storage.MustParseTitle("loose"), Lane: storage.DefaultLane, Topic: "core", Prefix: prefix}); err == nil {
		t.Error("CreateIssue(default type, no parent) succeeded; want a refusal")
	}
	// An epic may be top-level, and may sit inside another epic.
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Title: storage.MustParseTitle("top-level epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, Prefix: prefix}); err != nil {
		t.Errorf("CreateIssue(epic with no parent) error = %v; an epic is the one thing that may be top-level", err)
	}

	// Every parent is an epic: a create, a reparent, and the dep-add door onto
	// the same edge all refuse a leaf as the parent.
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Title: storage.MustParseTitle("under a leaf"), Lane: storage.DefaultLane, Topic: "core", ParentID: leaf.ID, Prefix: prefix}); err == nil {
		t.Error("CreateIssue(under a leaf) succeeded; want a refusal")
	}
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Title: storage.MustParseTitle("epic under a leaf"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: leaf.ID, Prefix: prefix}); err == nil {
		t.Error("CreateIssue(epic under a leaf) succeeded; want a refusal")
	}
	if _, err := st.SetParent(ctx, storage.SetParentInput{ChildID: nested.ID, ParentID: leaf.ID}); err == nil {
		t.Error("SetParent(epic under a leaf) succeeded; want a refusal")
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: nested.ID, DstID: leaf.ID, Type: model.RelParentChild}); err == nil {
		t.Error("AddRelation(parent-child onto a leaf) succeeded; want a refusal")
	}
	assertIssueIDs(t, "children of the leaf after the refusals", mustChildren(t, ctx, st, leaf.ID), nil)
	assertIssueIDs(t, "children of the epic after the refusals", mustChildren(t, ctx, st, epic.ID), []model.ID{leaf.ID, nested.ID})

	// The two file imports are gated before their first write: a file with a
	// loose leaf, or a leaf named as a parent, is refused whole, with nothing
	// of it landed.
	before := mustList(t, ctx, st, storage.ListIssuesFilter{IncludeDeleted: true, IncludeArchived: true})
	epicTitle, leafTitle, underTitle, topic := "bulk epic", "bulk leaf", "bulk under a leaf", "core"
	epicType, leafType, bugType := "epic", "task", "bug"
	for _, imp := range []struct {
		what string
		do   func() error
	}{
		{"ImportTree(a loose leaf after an epic)", func() error {
			_, err := st.ImportTree(ctx, prefix, "", []storage.ImportTreeSpec{
				{LocalID: "e", Title: "imported epic", IssueType: "epic", Topic: "core"},
				{LocalID: "l", Title: "loose leaf", IssueType: "task", Topic: "core"},
			})
			return err
		}},
		{"ImportTree(a leaf under a leaf)", func() error {
			_, err := st.ImportTree(ctx, prefix, "", []storage.ImportTreeSpec{
				{LocalID: "e", Title: "imported epic", IssueType: "epic", Topic: "core"},
				{LocalID: "l", Title: "imported leaf", IssueType: "task", Topic: "core", Parent: "e"},
				{LocalID: "u", Title: "under a leaf", IssueType: "bug", Topic: "core", Parent: "l"},
			})
			return err
		}},
		{"BulkApply(a loose leaf after an epic)", func() error {
			_, err := st.BulkApply(ctx, prefix, "ada", []storage.BulkIssueSpec{
				{LocalID: "e", Title: &epicTitle, Topic: &topic, IssueType: &epicType},
				{Title: &leafTitle, Topic: &topic, IssueType: &leafType},
			})
			return err
		}},
		{"BulkApply(a leaf under a leaf in the file)", func() error {
			_, err := st.BulkApply(ctx, prefix, "ada", []storage.BulkIssueSpec{
				{LocalID: "e", Title: &epicTitle, Topic: &topic, IssueType: &epicType},
				{LocalID: "l", Title: &leafTitle, Topic: &topic, IssueType: &leafType, Parent: ptr("e")},
				{Title: &underTitle, Topic: &topic, IssueType: &bugType, Parent: ptr("l")},
			})
			return err
		}},
	} {
		err := imp.do()
		var refused model.ValidationError
		if !errors.As(err, &refused) {
			t.Errorf("%s error = %v; want a ValidationError", imp.what, err)
		}
	}
	after := mustList(t, ctx, st, storage.ListIssuesFilter{IncludeDeleted: true, IncludeArchived: true})
	if len(after) != len(before) {
		t.Errorf("issues after the refused imports = %d, want %d: a file the gate refuses writes nothing", len(after), len(before))
	}

	// A leaf keeps its parent: neither detach door removes the edge, and the
	// refusal names the move that does what the caller meant.
	for _, detach := range []struct {
		door string
		do   func() error
	}{
		{"ClearParent", func() error { return st.ClearParent(ctx, leaf.ID) }},
		{"RemoveRelation(parent-child)", func() error { return st.RemoveRelation(ctx, leaf.ID, epic.ID, model.RelParentChild) }},
	} {
		err := detach.do()
		var refused model.ValidationError
		if !errors.As(err, &refused) {
			t.Errorf("%s on a leaf error = %v; want a ValidationError", detach.door, err)
		} else if !strings.Contains(err.Error(), "lit parent set") {
			t.Errorf("%s on a leaf error = %q; want it to name lit parent set as the move", detach.door, err)
		}
	}
	assertIssueIDs(t, "children of the epic after the detach refusals", mustChildren(t, ctx, st, epic.ID), []model.ID{leaf.ID, nested.ID})

	// A nested epic is the one thing a detach lifts to the top level, through
	// either door; the second finds nothing left to remove.
	if err := st.RemoveRelation(ctx, nested.ID, epic.ID, model.RelParentChild); err != nil {
		t.Fatalf("RemoveRelation(nested epic's parent edge) error = %v; an epic may be top-level", err)
	}
	assertIssueIDs(t, "children of the epic after lifting the nested epic", mustChildren(t, ctx, st, epic.ID), []model.ID{leaf.ID})
	assertParentAbsent(t, st.ClearParent(ctx, nested.ID), nested.ID, "ClearParent of the lifted epic")

	// A missing edge is still reported as missing before the rule is judged,
	// so a typo names the edge rather than the leaf.
	assertNotFound(t, st.RemoveRelation(ctx, leaf.ID, nested.ID, model.RelParentChild), "relation", "RemoveRelation of a parent edge the leaf does not hold")
}

// theHierarchyStaysATree pins the rule both engines owe the parent graph: an
// issue reaches a root by walking up, so no write may put a would-be parent at
// or below its own child. Both doors onto the edge are exercised, because a
// rule that holds for 'lit parent set' and not for 'lit dep add' is not a rule
// about the hierarchy — it is a rule about which command was typed.
//
// The assertion is on the STORED edges after each refusal, not on the error
// alone: a write that errored and still landed would satisfy an error-only
// check while leaving exactly the state this case exists to forbid.
func theHierarchyStaysATree(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	root := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("root epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	mid := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("mid epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: root.ID})
	leaf := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("leaf"), Lane: storage.DefaultLane, Topic: "core", ParentID: mid.ID})

	// Precondition that gives the case teeth: the chain really is root > mid >
	// leaf, so each refusal below is refusing a loop rather than a nonsense id.
	assertIssueIDs(t, "children of the root", mustChildren(t, ctx, st, root.ID), []model.ID{mid.ID})
	assertIssueIDs(t, "children of the mid epic", mustChildren(t, ctx, st, mid.ID), []model.ID{leaf.ID})

	refusals := []struct {
		what          string
		child, parent model.ID
	}{
		{"a parent under its own child", root.ID, mid.ID},
		{"a root under its own grandchild", root.ID, leaf.ID},
		{"a sub-epic under its own child", mid.ID, leaf.ID},
	}
	for _, r := range refusals {
		if _, err := st.SetParent(ctx, storage.SetParentInput{ChildID: r.child, ParentID: r.parent}); err == nil {
			t.Errorf("SetParent(%s) succeeded; it closes a parent cycle", r.what)
		}
		if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: r.child, DstID: r.parent, Type: model.RelParentChild}); err == nil {
			t.Errorf("AddRelation(%s) succeeded; it closes a parent cycle", r.what)
		}
	}

	// Every refusal left the tree exactly as it found it.
	assertIssueIDs(t, "children of the root after the refusals", mustChildren(t, ctx, st, root.ID), []model.ID{mid.ID})
	assertIssueIDs(t, "children of the mid epic after the refusals", mustChildren(t, ctx, st, mid.ID), []model.ID{leaf.ID})

	// A move that closes no loop still works, or the rule has simply broken
	// reparenting.
	sibling := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("sibling epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	if _, err := st.SetParent(ctx, storage.SetParentInput{ChildID: leaf.ID, ParentID: sibling.ID}); err != nil {
		t.Fatalf("SetParent(leaf under an unrelated epic) error = %v; this move closes no cycle", err)
	}
	assertIssueIDs(t, "children of the sibling epic", mustChildren(t, ctx, st, sibling.ID), []model.ID{leaf.ID})
	assertIssueIDs(t, "children of the mid epic after the move", mustChildren(t, ctx, st, mid.ID), nil)
}

// blocksNeverRunsAlongTheHierarchy pins that a blocked-by edge between an issue and
// any of its ancestors is refused at every depth and in both directions, and on
// each write path that can create one: AddRelation and both import formats.
// Depth is the point — a check that compared nearest epics refused the
// direct-child case and let everything two levels down through.
func blocksNeverRunsAlongTheHierarchy(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	root := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("root epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	mid := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("mid epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: root.ID})
	leaf := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("leaf"), Lane: storage.DefaultLane, Topic: "core", ParentID: mid.ID})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("direct child"), Lane: storage.DefaultLane, Topic: "core", ParentID: root.ID})

	refusedPairs := []struct {
		what                  string
		dependent, dependency model.ID
	}{
		{"a leaf blocking its grandparent epic", root.ID, leaf.ID},
		{"a grandparent epic blocking its leaf", leaf.ID, root.ID},
		{"a sub-epic blocking its parent epic", root.ID, mid.ID},
		{"an epic blocking its sub-epic", mid.ID, root.ID},
		{"a leaf blocking its parent epic", mid.ID, leaf.ID},
		{"a direct child blocking its epic", root.ID, child.ID},
	}
	for _, r := range refusedPairs {
		_, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: r.dependent, DstID: r.dependency, Type: model.RelBlockedBy})
		assertHierarchyBlocksRefused(t, err, "AddRelation("+r.what+")")
	}
	for _, id := range []model.ID{root.ID, mid.ID, leaf.ID, child.ID} {
		edges, err := st.ListRelationsForIssue(ctx, id, model.RelBlockedBy)
		if err != nil {
			t.Fatalf("ListRelationsForIssue(%s) error = %v", id, err)
		}
		if len(edges) != 0 {
			t.Errorf("blocked-by edges at %s after the refusals = %+v, want none", id, edges)
		}
	}

	// Branches of one tree are not ancestry: the direct child and the leaf
	// share an ancestor but neither sits above the other.
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: leaf.ID, DstID: child.ID, Type: model.RelBlockedBy}); err != nil {
		t.Fatalf("AddRelation(leaf depends on a cousin) error = %v; neither is above the other", err)
	}

	// Ancestry is the line, not the tree: a second sub-epic beside mid and an
	// issue under it sit in root's tree with mid and leaf, yet neither branch is
	// above the other, so edges between the branches are accepted at every
	// depth.
	holder := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("sibling sub-epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: root.ID})
	held := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("held leaf"), Lane: storage.DefaultLane, Topic: "core", ParentID: holder.ID})
	accepted := []struct {
		what                  string
		dependent, dependency model.ID
	}{
		{"a sub-epic blocking its sibling sub-epic", holder.ID, mid.ID},
		{"a sub-epic blocking a leaf under its sibling", mid.ID, held.ID},
		{"a leaf blocking its parent's sibling sub-epic", held.ID, mid.ID},
	}
	for _, a := range accepted {
		if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: a.dependent, DstID: a.dependency, Type: model.RelBlockedBy}); err != nil {
			t.Errorf("AddRelation(%s) error = %v; neither is above the other", a.what, err)
		}
		if err := st.RemoveRelation(ctx, a.dependent, a.dependency, model.RelBlockedBy); err != nil {
			t.Fatalf("RemoveRelation(%s) error = %v", a.what, err)
		}
	}

	_, err := st.ImportTree(ctx, prefix, "", []storage.ImportTreeSpec{
		{LocalID: "e", Title: "imported epic", IssueType: "epic", Topic: "core"},
		{LocalID: "s", Title: "imported sub-epic", IssueType: "epic", Topic: "core", Parent: "e"},
		{LocalID: "l", Title: "imported leaf", IssueType: "task", Topic: "core", Parent: "s", BlockedBy: []string{"e"}},
	})
	assertHierarchyBlocksRefused(t, err, "ImportTree(a leaf depending on its grandparent epic)")

	title, topic, issueType := "bulk leaf", "core", "task"
	_, err = st.BulkApply(ctx, prefix, "ada", []storage.BulkIssueSpec{
		{Title: &title, Topic: &topic, IssueType: &issueType, Parent: ptr(mid.ID.Raw()), BlockedBy: ptr(model.RawIDs([]model.ID{root.ID}))},
	})
	assertHierarchyBlocksRefused(t, err, "BulkApply(a leaf depending on its grandparent epic)")
}

// blocksNeverOrdersTwoLeavesOfOneEpic pins the other half of the same-epic
// rule: a blocked-by edge between two leaves directly under one epic is
// refused on each write path that can create one — AddRelation, and both
// import formats whether the file names the epic by local_id or by real id.
// Edges that order work units stay legal: a leaf against the sub-epic beside
// it, either way round, and leaves of two different epics.
func blocksNeverOrdersTwoLeavesOfOneEpic(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	first := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeBug, ParentID: epic.ID})
	sub := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("sub-epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic, ParentID: epic.ID})
	other := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("other epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	elsewhere := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("elsewhere"), Lane: storage.DefaultLane, Topic: "core", ParentID: other.ID})

	_, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: second.ID, DstID: first.ID, Type: model.RelBlockedBy})
	assertHierarchyBlocksRefused(t, err, "AddRelation(a leaf blocked by the leaf beside it)")
	// A leaf is not its own sibling: its self-edge is refused as a self-edge.
	_, err = st.AddRelation(ctx, storage.AddRelationInput{SrcID: first.ID, DstID: first.ID, Type: model.RelBlockedBy})
	assertRuleRefused(t, err, storage.RuleSelfLoop, "AddRelation(a leaf blocked by itself)")
	if want := first.ID.Raw() + " cannot be blocked by itself"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("AddRelation(a leaf blocked by itself) error = %v, want it to carry %q", err, want)
	}
	edges, err := st.ListRelationsForIssue(ctx, second.ID, model.RelBlockedBy)
	if err != nil {
		t.Fatalf("ListRelationsForIssue(%s) error = %v", second.ID, err)
	}
	if len(edges) != 0 {
		t.Errorf("blocked-by edges at %s after the refusal = %+v, want none", second.ID, edges)
	}

	_, err = st.ImportTree(ctx, prefix, "", []storage.ImportTreeSpec{
		{LocalID: "e", Title: "imported epic", IssueType: "epic", Topic: "core"},
		{LocalID: "a", Title: "imported first", IssueType: "task", Topic: "core", Parent: "e"},
		{LocalID: "b", Title: "imported second", IssueType: "task", Topic: "core", Parent: "e", BlockedBy: []string{"a"}},
	})
	assertHierarchyBlocksRefused(t, err, "ImportTree(a leaf blocked by the leaf beside it)")

	title, topic, epicType, taskType := "bulk", "core", "epic", "task"
	_, err = st.BulkApply(ctx, prefix, "ada", []storage.BulkIssueSpec{
		{LocalID: "e", Title: &title, Topic: &topic, IssueType: &epicType},
		{LocalID: "a", Title: &title, Topic: &topic, IssueType: &taskType, Parent: ptr("e")},
		{Title: &title, Topic: &topic, IssueType: &taskType, Parent: ptr("e"), BlockedBy: ptr([]string{"a"})},
	})
	assertHierarchyBlocksRefused(t, err, "BulkApply(a leaf blocked by the leaf beside it, epic in the file)")
	_, err = st.BulkApply(ctx, prefix, "ada", []storage.BulkIssueSpec{
		{Title: &title, Topic: &topic, IssueType: &taskType, Parent: ptr(epic.ID.Raw()), BlockedBy: ptr(model.RawIDs([]model.ID{first.ID}))},
	})
	assertHierarchyBlocksRefused(t, err, "BulkApply(a leaf blocked by an existing leaf beside it)")

	accepted := []struct {
		what                  string
		dependent, dependency model.ID
	}{
		{"a leaf blocked by the sub-epic beside it", first.ID, sub.ID},
		{"a sub-epic blocked by the leaf beside it", sub.ID, first.ID},
		{"a leaf blocked by a leaf of another epic", first.ID, elsewhere.ID},
	}
	for _, a := range accepted {
		if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: a.dependent, DstID: a.dependency, Type: model.RelBlockedBy}); err != nil {
			t.Errorf("AddRelation(%s) error = %v; it orders work units, not two leaves of one epic", a.what, err)
		}
		if err := st.RemoveRelation(ctx, a.dependent, a.dependency, model.RelBlockedBy); err != nil {
			t.Fatalf("RemoveRelation(%s) error = %v", a.what, err)
		}
	}

	// A reparent can leave an edge between two leaves of one epic behind. The
	// reverse edge then also closes a cycle, and is refused as an edge inside
	// the epic, the refusal that names the fix.
	if _, err := st.SetParent(ctx, storage.SetParentInput{ChildID: second.ID, ParentID: other.ID}); err != nil {
		t.Fatalf("SetParent(%s into the other epic) error = %v", second.ID, err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: second.ID, DstID: first.ID, Type: model.RelBlockedBy}); err != nil {
		t.Fatalf("AddRelation(%s blocked by %s, across epics) error = %v", second.ID, first.ID, err)
	}
	if _, err := st.SetParent(ctx, storage.SetParentInput{ChildID: second.ID, ParentID: epic.ID}); err != nil {
		t.Fatalf("SetParent(%s back into its epic) error = %v", second.ID, err)
	}
	_, err = st.AddRelation(ctx, storage.AddRelationInput{SrcID: first.ID, DstID: second.ID, Type: model.RelBlockedBy})
	assertHierarchyBlocksRefused(t, err, "AddRelation(a leaf blocked by the leaf beside it, closing a cycle)")
	// The edge left behind is already held, so adding it again is answered as
	// held: the same-epic rule judges writes, and this one would change nothing.
	_, err = st.AddRelation(ctx, storage.AddRelationInput{SrcID: second.ID, DstID: first.ID, Type: model.RelBlockedBy})
	if want := (storage.RelationExistsError{SrcID: second.ID, DstID: first.ID, Type: model.RelBlockedBy}); !errors.Is(err, want) {
		t.Errorf("AddRelation(the edge a reparent left inside the epic, again) error = %v, want %+v", err, want)
	}
}

func assertHierarchyBlocksRefused(t *testing.T, err error, what string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s succeeded; want the same-epic refusal", what)
		return
	}
	assertRuleRefused(t, err, storage.RuleSameEpic, what)
	if !strings.Contains(err.Error(), storage.SameEpicBlocksRejectionMessage) {
		t.Errorf("%s error = %q, want it to carry %q", what, err, storage.SameEpicBlocksRejectionMessage)
	}
}

func topicsDeriveFromIssues(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: model.TypeEpic})
	mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("one"), Lane: storage.DefaultLane, Topic: "renderer", ParentID: epic.ID})
	mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("two"), Lane: storage.DefaultLane, Topic: "renderer", ParentID: epic.ID})
	mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("three"), Lane: storage.DefaultLane, Topic: "parser", ParentID: epic.ID})

	topics, err := st.ListTopics(ctx)
	if err != nil {
		t.Fatalf("ListTopics error = %v", err)
	}
	// Topics are derived vocabulary — distinct, ascending, never a stored list
	// that could disagree with the issues.
	assertStrings(t, "topics", topics, []string{"parser", "renderer"})
}

// issueIdentitiesCoverEveryRow pins that the identity read ignores retention —
// an archived or deleted issue's id still occupies its prefix — and answers in
// id order with the topic each issue was created under.
func issueIdentitiesCoverEveryRow(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "parser", ParentID: epic.ID})
	archived := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("archived"), Lane: storage.DefaultLane, Topic: "renderer", ParentID: epic.ID})
	deleted := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("deleted"), Lane: storage.DefaultLane, Topic: "renderer", ParentID: epic.ID})
	if _, err := st.Apply(ctx, archived.ID, storage.Change{Action: model.Archive{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply archive error = %v", err)
	}
	if _, err := st.Apply(ctx, deleted.ID, storage.Change{Action: model.Delete{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply delete error = %v", err)
	}

	got, err := st.ListIssueIdentities(ctx)
	if err != nil {
		t.Fatalf("ListIssueIdentities error = %v", err)
	}
	want := []storage.IssueIdentity{
		{ID: epic.ID, Topic: "core"},
		{ID: child.ID, Topic: "parser"},
		{ID: archived.ID, Topic: "renderer"},
		{ID: deleted.ID, Topic: "renderer"},
	}
	slices.SortFunc(want, func(a, b storage.IssueIdentity) int { return cmp.Compare(a.ID, b.ID) })
	if !slices.Equal(got, want) {
		t.Errorf("ListIssueIdentities = %v, want %v", got, want)
	}
}

func exportCarriesWholeStore(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// One instant for the whole case, so every event this store holds shares a
	// stamp and the export's order is decided entirely by the id tie-break.
	clk.Pin(earlierInstant)
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	child := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID, Labels: []string{"perf"}})
	if _, _, err := st.AddComment(ctx, storage.AddCommentInput{IssueID: child.ID, Body: storagetest.CommentBody(t, "note"), CreatedBy: "ada"}); err != nil {
		t.Fatalf("AddComment error = %v", err)
	}
	archived := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("archived"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	if _, err := st.Apply(ctx, archived.ID, storage.Change{Action: model.Archive{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply archive error = %v", err)
	}

	// Same-tick ties are what make the export's ordering observable at all: with
	// every timestamp distinct, recording order and (created_at, id) coincide,
	// and this case would pass an engine that exported its raw recording order,
	// which is the defect it exists to catch.
	//
	// The pinned clock is what supplies the tie. Every event below shares one
	// instant, so a broken export fails every run.
	tied := make([]model.ID, 0, 3)
	for _, name := range []string{"a", "b", "c"} {
		issue := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("tied " + name), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
		title := "started " + name
		if _, err := st.Apply(ctx, issue.ID, storage.Change{
			Action: model.Start{Assignee: "ada"},
			Fields: storage.UpdateIssueInput{Title: &title},
			Actor:  "ada",
		}); err != nil {
			t.Fatalf("Apply combined action-and-fields change to %q error = %v", name, err)
		}
		tied = append(tied, issue.ID)
	}

	export, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export error = %v", err)
	}
	// Export is the differential oracle's surface, so it is the WHOLE store —
	// out-of-flow issues included. An export that honored the listing default
	// would silently drop archived work from every backup and every diff.
	leaves := append([]model.ID{child.ID, archived.ID}, tied...)
	assertIssueIDs(t, "exported issues", export.Issues, append([]model.ID{epic.ID}, leaves...))
	// Every leaf holds a parent edge to the epic, and the export carries each
	// one — the archived leaf's included.
	var parented []model.ID
	for _, rel := range export.Relations {
		if rel.Type != model.RelParentChild || rel.DstID != epic.ID {
			t.Errorf("exported relation %+v, want a parent edge onto the epic", rel)
			continue
		}
		parented = append(parented, rel.SrcID)
	}
	slices.Sort(parented)
	wantParented := slices.Clone(leaves)
	slices.Sort(wantParented)
	assertStrings(t, "exported parent edges", parented, wantParented)
	if len(export.Comments) != 1 || export.Comments[0].IssueID != child.ID {
		t.Errorf("exported comments = %+v, want the one comment", export.Comments)
	}
	if len(export.Labels) != 1 || export.Labels[0].Name != "perf" {
		t.Errorf("exported labels = %+v, want the one label", export.Labels)
	}
	if len(export.Events) == 0 {
		t.Error("exported events are empty; the history must travel with the state")
	}
	// Export and ListAllEvents are two reads of one ordered history, so they
	// must agree. events_are_totally_ordered pins ListAllEvents to the
	// contract's (created_at, id); this pins Export to ListAllEvents. Together
	// they say the export is ordered without restating the ordering rule in a
	// second place that could drift from it. An engine serving raw recording
	// order here would diverge from ITSELF on any same-tick tie — before the
	// oracle ever compared two engines. [LAW:one-source-of-truth]
	listed, err := st.ListAllEvents(ctx)
	if err != nil {
		t.Fatalf("ListAllEvents error = %v", err)
	}
	if !slices.EqualFunc(export.Events, listed, func(a, b model.IssueEvent) bool { return a.ID == b.ID }) {
		t.Errorf("Export's event order differs from ListAllEvents':\n  export = %v\n  list   = %v",
			eventIDsOf(export.Events), eventIDsOf(listed))
	}
	if export.ExportedAt.IsZero() {
		t.Error("ExportedAt is zero; an export must say when it was taken")
	}
}

// eventIDsOf renders an event sequence as its ids, so an ordering failure names
// the sequence instead of dumping whole structs.
func eventIDsOf(events []model.IssueEvent) []model.ID {
	ids := make([]model.ID, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	return ids
}

func bulkApplyCreatesAndUpdates(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	title := "parent doc"
	childTitle := "child doc"
	topic := "core"
	issueType := "task"
	epicType := "epic"

	// leaf is deliberately listed before the root it parents to: creation must
	// reorder to referent-first, so the asserted sequence below fails for an
	// engine that reports file order — not just one that reports map order.
	result, err := st.BulkApply(ctx, prefix, "ada", []storage.BulkIssueSpec{
		{LocalID: "leaf", Title: &childTitle, Topic: &topic, IssueType: &issueType, Parent: ptr("root")},
		{LocalID: "root", Title: &title, Topic: &topic, IssueType: &epicType},
	})
	if err != nil {
		t.Fatalf("BulkApply error = %v", err)
	}
	// A create document is nameable by the LocalID it chose, which is what lets
	// the batch wire its own internal references before any id exists — and the
	// report lists creates in creation order (parent before child), so the same
	// file reports the same sequence on every run.
	assertStrings(t, "bulk created refs in creation order", refsOf(result.Created), []string{"root", "leaf"})
	rootID, ok := createdID(result.Created, "root")
	if !ok {
		t.Fatalf("BulkApply Created = %+v, want a root entry", result.Created)
	}
	leafID, ok := createdID(result.Created, "leaf")
	if !ok {
		t.Fatalf("BulkApply Created = %+v, want a leaf entry", result.Created)
	}
	assertIssueIDs(t, "children wired by local id", mustChildren(t, ctx, st, rootID), []model.ID{leafID})

	// A document that names a real id is an update, not a second create.
	newTitle := "retitled by bulk"
	result, err = st.BulkApply(ctx, prefix, "ada", []storage.BulkIssueSpec{{ID: leafID.Raw(), Title: &newTitle}})
	if err != nil {
		t.Fatalf("BulkApply update error = %v", err)
	}
	assertStrings(t, "bulk updated ids", result.Updated, []model.ID{leafID})
	if len(result.Created) != 0 {
		t.Errorf("BulkApply Created = %+v, want none for an update-only batch", result.Created)
	}
	read, err := st.GetIssue(ctx, leafID)
	if err != nil {
		t.Fatalf("GetIssue error = %v", err)
	}
	if read.Title.Raw() != newTitle {
		t.Errorf("Title = %q, want %q", read.Title, newTitle)
	}
}

// bulkFileOrdersItsRankTopDocuments is the contract behind reordering a
// backlog with one `lit import`: the documents stating `rank: top` lead their
// frame in file order, every issue the file does not name keeps its place
// below them, and importing the file again once its order has landed writes
// nothing — no key and no updated_at changes, though the clock has moved.
func bulkFileOrdersItsRankTopDocuments(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	clk.Pin(start)
	// The top level holds only epics, so they are the frame a top-level order
	// is read in. Two of the twelve go unnamed and must follow the ten.
	epics := make([]model.Issue, 12)
	for i := range epics {
		epics[i] = mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle(fmt.Sprintf("epic %d", i)), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	}
	top := "top"
	var specs []storage.BulkIssueSpec
	var want []model.ID
	for _, n := range []int{7, 2, 9, 0, 5, 3, 8, 1, 6, 4} {
		specs = append(specs, storage.BulkIssueSpec{ID: epics[n].ID.Raw(), Rank: &top})
		want = append(want, epics[n].ID)
	}
	want = append(want, epics[10].ID, epics[11].ID)

	clk.Pin(start.Add(time.Hour))
	result, err := st.BulkApply(ctx, prefix, "ada", specs)
	if err != nil {
		t.Fatalf("BulkApply error = %v", err)
	}
	assertOrder(t, ctx, st, "after one import of the ordering", want...)
	if len(result.Updated) != 0 {
		t.Errorf("BulkApply Updated = %v, want none: the documents state only rank", result.Updated)
	}
	if got := len(result.Ranked.IDs); got != 10 {
		t.Errorf("BulkApply ranked %d issues, want 10", got)
	}
	landed := mustList(t, ctx, st, storage.ListIssuesFilter{})

	clk.Pin(start.Add(2 * time.Hour))
	if _, err := st.BulkApply(ctx, prefix, "ada", specs); err != nil {
		t.Fatalf("BulkApply again error = %v", err)
	}
	again := mustList(t, ctx, st, storage.ListIssuesFilter{})
	assertIssueIDs(t, "after importing the same ordering again", again, want)
	for i, issue := range again {
		if issue.Rank != landed[i].Rank || !issue.UpdatedAt.Equal(landed[i].UpdatedAt) {
			t.Errorf("importing a landed ordering again rewrote %s: rank %q -> %q, updated_at %v -> %v", issue.ID, landed[i].Rank, issue.Rank, landed[i].UpdatedAt, issue.UpdatedAt)
		}
	}
}

// bulkFileRanksACreateAtTheTopOfItsEpic: a create document's `rank: top` is
// the same ordering an update's is, so a new child stated with it leads its
// epic's children — and a file whose ordering is one document is that issue
// sent to the top of its frame.
func bulkFileRanksACreateAtTheTopOfItsEpic(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	first := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	second := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	title, topic, task, top := "new", "core", "task", "top"
	result, err := st.BulkApply(ctx, prefix, "ada", []storage.BulkIssueSpec{
		{Title: &title, Topic: &topic, IssueType: &task, Parent: ptr(epic.ID.Raw()), Rank: &top},
	})
	if err != nil {
		t.Fatalf("BulkApply error = %v", err)
	}
	if len(result.Created) != 1 {
		t.Fatalf("BulkApply Created = %+v, want one", result.Created)
	}
	created := result.Created[0].ID
	if result.Ranked.Frame != storage.Frame(epic.ID) {
		t.Errorf("the ordering landed in frame %q, want the epic %s", result.Ranked.Frame, epic.ID)
	}
	frame := map[model.ID]struct{}{created: {}, first.ID: {}, second.ID: {}}
	assertIssueIDs(t, "the epic's children", childrenOf(mustList(t, ctx, st, storage.ListIssuesFilter{}), frame), []model.ID{created, first.ID, second.ID})
}

func importTreeMapsLocalIDs(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// The file lists dependents first: other depends on leaf, and both parent
	// to root, so creation must reverse the file order — the asserted sequence
	// below fails for an engine that reports file order instead of creation
	// order. other is a sub-epic: between two leaves of one epic a blocked_by
	// is refused, since rank orders them.
	result, err := st.ImportTree(ctx, prefix, "", []storage.ImportTreeSpec{
		{LocalID: "other", Title: "other", IssueType: "epic", Topic: "core", Parent: "root", BlockedBy: []string{"leaf"}},
		{LocalID: "leaf", Title: "leaf", IssueType: "task", Topic: "core", Parent: "root"},
		{LocalID: "root", Title: "root", IssueType: "epic", Topic: "core"},
	})
	if err != nil {
		t.Fatalf("ImportTree error = %v", err)
	}
	// The report lists creates in creation order — referents before the specs
	// that name them — so the same file reports the same sequence on every run.
	assertStrings(t, "imported refs in creation order", refsOf(result.Created), []string{"root", "leaf", "other"})
	rootID := mustCreatedID(t, result.Created, "root")
	leafID := mustCreatedID(t, result.Created, "leaf")
	otherID := mustCreatedID(t, result.Created, "other")
	assertIssueIDs(t, "imported children", mustChildren(t, ctx, st, rootID), []model.ID{leafID, otherID})

	// blocked_by in the file means "this issue is blocked by that one", so the
	// dependent is the edge's src.
	edges, err := st.ListRelationsForIssue(ctx, otherID, model.RelBlockedBy)
	if err != nil {
		t.Fatalf("ListRelationsForIssue error = %v", err)
	}
	if len(edges) != 1 || edges[0].SrcID != otherID || edges[0].DstID != leafID {
		t.Errorf("imported dependency edges = %+v, want other→leaf", edges)
	}
}

// createdID looks up one create's real id in a result's ordered report.
func createdID(created []storage.IDMapping, ref string) (model.ID, bool) {
	for _, m := range created {
		if m.Ref == ref {
			return m.ID, true
		}
	}
	return "", false
}

func mustCreatedID(t *testing.T, created []storage.IDMapping, ref string) model.ID {
	t.Helper()
	id, ok := createdID(created, ref)
	if !ok {
		t.Fatalf("created report = %+v, want a %q entry", created, ref)
	}
	return id
}

// refsOf renders a created report as its refs, so an ordering failure names
// the sequence instead of dumping whole structs.
func refsOf(created []storage.IDMapping) []string {
	refs := make([]string, 0, len(created))
	for _, m := range created {
		refs = append(refs, m.Ref)
	}
	return refs
}

func attributionStampsEvents(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// Before attribution is named, work is recorded unattributed rather than
	// half-attributed — the read-mode open of a never-mutated checkout.
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	before := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("anonymous"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	st.AttributeTo("stream-token")
	after := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("attributed"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})

	byIssue := map[model.ID][]model.IssueEvent{}
	for _, e := range mustEvents(t, ctx, st) {
		byIssue[e.IssueID] = append(byIssue[e.IssueID], e)
	}
	for _, e := range byIssue[before.ID] {
		if e.Attribution.Present() {
			t.Errorf("event %q carries attribution written before AttributeTo", e.ID)
		}
	}
	if len(byIssue[after.ID]) == 0 {
		t.Fatal("the attributed issue recorded no events")
	}
	for _, e := range byIssue[after.ID] {
		// Attribution is the store's, stamped at its one insertion point, so it
		// is on every event a mutation produced rather than on the ones a call
		// site remembered to stamp.
		if !e.Attribution.Present() {
			t.Errorf("event %q carries no attribution after AttributeTo", e.ID)
		}
		if e.Attribution.Stream() != "stream-token" {
			t.Errorf("event %q stream = %q, want stream-token", e.ID, e.Attribution.Stream())
		}
		// The pair is complete or absent; a stream with no workspace to scope
		// it is a half-fact the type refuses to carry.
		if e.Attribution.Workspace() == "" {
			t.Errorf("event %q has a stream but no workspace", e.ID)
		}
	}
}

func observersHearEveryChange(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	task := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("task"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	type heard struct {
		action model.Action
		id     model.ID
		title  string
	}
	var got []heard
	st.ObserveChanges(func(c storage.Change, issue model.Issue) {
		got = append(got, heard{c.Action, issue.ID, issue.Title.Raw()})
	})

	retitle := func(title string) storage.UpdateIssueInput { return storage.UpdateIssueInput{Title: &title} }
	if _, err := st.Apply(ctx, task.ID, storage.Change{Actor: "ada", Fields: retitle("by apply")}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Apply(ctx, task.ID, storage.Change{Actor: "ada", Action: model.Start{Assignee: "ada"}}); err != nil {
		t.Fatal(err)
	}
	// The observer hears a bulk batch's update as it hears a lone Apply, once
	// the batch lands. A refused batch writes nothing, so an update ahead of
	// its refusal is never heard: it was never made.
	bulkTitle, neverTitle := "by bulk", "never"
	if _, err := st.BulkApply(ctx, "", "ada", []storage.BulkIssueSpec{
		{ID: task.ID.Raw(), Title: &neverTitle},
		{ID: task.ID.Raw() + "-missing", Title: &neverTitle},
	}); err == nil {
		t.Fatal("BulkApply naming a missing issue succeeded; want an error")
	}
	if _, err := st.BulkApply(ctx, "", "ada", []storage.BulkIssueSpec{{ID: task.ID.Raw(), Title: &bulkTitle}}); err != nil {
		t.Fatal(err)
	}
	want := []heard{
		{nil, task.ID, "by apply"},
		{model.Start{Assignee: "ada"}, task.ID, "by apply"},
		{nil, task.ID, "by bulk"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("observer heard %+v\nwant %+v", got, want)
	}
}

func localIssueCountTracksCreates(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	// A store with nothing in it reports zero rather than failing: "no issues
	// yet" is a real state, not a fault.
	count, err := st.LocalIssueCount(ctx)
	if err != nil {
		t.Fatalf("LocalIssueCount error = %v", err)
	}
	if count != 0 {
		t.Errorf("LocalIssueCount on a fresh engine = %d, want 0", count)
	}

	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("one"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	deleted := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("two"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	if _, err := st.Apply(ctx, deleted.ID, storage.Change{Action: model.Delete{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply delete error = %v", err)
	}

	count, err = st.LocalIssueCount(ctx)
	if err != nil {
		t.Fatalf("LocalIssueCount error = %v", err)
	}
	// It counts what the store holds, which is the adopt-safety question —
	// the epic is a row, and a soft-deleted issue is still work that would be
	// lost.
	if count != 3 {
		t.Errorf("LocalIssueCount = %d, want 3", count)
	}
}

// --- helpers -------------------------------------------------------------
//
// Every helper fails the test rather than returning an error to be checked, so
// a case body reads as the behavioral statement it is and not as error
// plumbing around one.

func mustCreate(t *testing.T, ctx context.Context, st storage.Store, in storage.CreateIssueInput) model.Issue {
	t.Helper()
	in.Prefix = prefix
	issue, err := st.CreateIssue(ctx, in)
	if err != nil {
		t.Fatalf("CreateIssue(%q) error = %v", in.Title, err)
	}
	return issue
}

func mustList(t *testing.T, ctx context.Context, st storage.Store, filter storage.ListIssuesFilter) []model.Issue {
	t.Helper()
	issues, err := st.ListIssues(ctx, filter)
	if err != nil {
		t.Fatalf("ListIssues(%+v) error = %v", filter, err)
	}
	return issues
}

func mustGet(t *testing.T, ctx context.Context, st storage.Store, id model.ID) model.Issue {
	t.Helper()
	issue, err := st.GetIssue(ctx, id)
	if err != nil {
		t.Fatalf("GetIssue(%q) error = %v", id, err)
	}
	return issue
}

// mustChildren lists every child of parentID the edge records, in every
// retention state, so a membership assertion is never narrowed by visibility.
func mustChildren(t *testing.T, ctx context.Context, st storage.Store, parentID model.ID) []model.Issue {
	t.Helper()
	return mustList(t, ctx, st, storage.ListIssuesFilter{ParentIDs: []model.ID{parentID}, IncludeArchived: true, IncludeDeleted: true})
}

func mustEvents(t *testing.T, ctx context.Context, st storage.Store) []model.IssueEvent {
	t.Helper()
	events, err := st.ListAllEvents(ctx)
	if err != nil {
		t.Fatalf("ListAllEvents error = %v", err)
	}
	return events
}

// assertOrder pins the order of a default (unsorted) listing, which is the
// only surface through which rank is observable across engines — the Rank
// value itself is an engine's own encoding and is deliberately never asserted.
func assertOrder(t *testing.T, ctx context.Context, st storage.Store, what string, want ...model.ID) {
	t.Helper()
	assertIssueIDs(t, what, mustList(t, ctx, st, storage.ListIssuesFilter{}), want)
}

// assertState reads an issue back and pins its derived category, including
// the out-of-flow issues a default listing would not show.
func assertState(t *testing.T, ctx context.Context, st storage.Store, id model.ID, want model.Category, why string) {
	t.Helper()
	issue, err := st.GetIssue(ctx, id)
	if err != nil {
		t.Fatalf("GetIssue(%q) error = %v", id, err)
	}
	if issue.Category() != want {
		t.Errorf("Category of %s = %q, want %q — %s", id, issue.Category(), want, why)
	}
}

// assertPrecedes pins a relative position without pinning the whole listing,
// for the cases where the contract states which of two issues comes first and
// says nothing about what else sits between them.
func assertPrecedes(t *testing.T, issues []model.Issue, first, second model.ID) {
	t.Helper()
	firstAt, secondAt := -1, -1
	for i, issue := range issues {
		switch issue.ID {
		case first:
			firstAt = i
		case second:
			secondAt = i
		}
	}
	if firstAt < 0 || secondAt < 0 {
		t.Fatalf("listing is missing %s or %s: %v", first, second, issues)
	}
	if firstAt > secondAt {
		t.Errorf("%s follows %s in the listing; want it to precede", first, second)
	}
}

// assertDistinctRanks fails when two listed issues carry the same rank. An
// engine's rank encoding is its own business — this suite reads rank only
// through the order of a listing — but one rank per issue is the contract
// behind that order, and the same law VerifyCandidate applies to a rebuilt
// workspace. Two issues sharing a key are two issues whose order is decided by
// the id tiebreak instead of by anything a caller ranked.
func assertDistinctRanks(t *testing.T, issues []model.Issue) {
	t.Helper()
	holder := make(map[string]model.ID, len(issues))
	for _, issue := range issues {
		if issue.Rank == "" {
			continue
		}
		if other, taken := holder[issue.Rank]; taken {
			t.Errorf("issues %s and %s both hold rank %q; a rank orders one issue", other, issue.ID, issue.Rank)
			continue
		}
		holder[issue.Rank] = issue.ID
	}
}

func assertIssueIDs(t *testing.T, what string, got []model.Issue, want []model.ID) {
	t.Helper()
	ids := make([]model.ID, 0, len(got))
	for _, issue := range got {
		ids = append(ids, issue.ID)
	}
	assertStrings(t, what, ids, want)
}

// assertStrings compares sequences by content and order. A nil result and an
// empty one compare equal on purpose: "there is nothing here" is one fact, and
// an engine that spelled it as nil rather than as a zero-length slice has not
// behaved differently.
func assertStrings[S ~string](t *testing.T, what string, got, want []S) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// assertWroteNothing fails unless st holds exactly what before held: a refused
// import file writes nothing, so its whole export — tombstones, edges, ranks,
// labels and events included — is the export taken before it. A count of rows
// would pass a refusal that left its creates behind as deleted issues.
func assertWroteNothing(t *testing.T, ctx context.Context, st storage.Store, before model.Export, what string) {
	t.Helper()
	after := mustExport(t, ctx, st)
	after.ExportedAt = before.ExportedAt
	if reflect.DeepEqual(after, before) {
		return
	}
	t.Errorf("%s wrote to the store; want a refused file to write nothing: issues %d -> %d, relations %d -> %d, labels %d -> %d, events %d -> %d, comments %d -> %d",
		what, len(before.Issues), len(after.Issues), len(before.Relations), len(after.Relations), len(before.Labels), len(after.Labels), len(before.Events), len(after.Events), len(before.Comments), len(after.Comments))
}

// assertRefused pins a rejected value to the contract's refusal type: the CLI
// reads it as "change the input", where any other error reads as a fault worth
// retrying.
func assertRefused(t *testing.T, err error, what string) {
	t.Helper()
	var refused model.ValidationError
	if !errors.As(err, &refused) {
		t.Errorf("%s error = %v, want model.ValidationError", what, err)
	}
}

// assertRuleRefused pins a refused edge to the rule that refused it: the rule,
// not the message, is what every engine must agree on, since dep's event
// records it.
func assertRuleRefused(t *testing.T, err error, rule storage.RelationRule, what string) {
	t.Helper()
	var refused storage.RelationRuleError
	if !errors.As(err, &refused) || refused.Rule != rule {
		t.Errorf("%s error = %v, want a storage.RelationRuleError for rule %s", what, err, rule)
	}
}

// assertNotFound pins the identity of the contract's absence error, entity
// included: callers dispatch on the type, and the entity is what tells a user
// WHICH thing was missing when an operation touches several.
func assertNotFound(t *testing.T, err error, entity, what string) {
	t.Helper()
	var notFound storage.NotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("%s error = %v, want storage.NotFoundError", what, err)
	}
	if notFound.Entity != entity {
		t.Errorf("%s reported entity %q, want %q", what, notFound.Entity, entity)
	}
}

// assertParentAbsent pins the satisfied answer to clearing a parent that is
// not there: the child it names and the relation type, not a refusal.
func assertParentAbsent(t *testing.T, err error, childID model.ID, what string) {
	t.Helper()
	want := storage.RelationAbsentError{SrcID: childID, Type: model.RelParentChild}
	var absent storage.RelationAbsentError
	if !errors.As(err, &absent) || absent != want {
		t.Fatalf("%s error = %v, want %#v", what, err, want)
	}
}

func ptr[T any](v T) *T { return &v }
