package model

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The record collections a store holds, each declared once. A declaration is
// reached through its function, never an assignable variable, so the typed
// callers and the registry read one value. [LAW:one-source-of-truth]

// Declared is the registry of every record collection a store holds, in
// Export's field order.
func Declared() Registry { return declared }

// Comments, Events, Purges, PlanReviews and ConfigApplies are the
// declarations.
func Comments() OwnedRecords[Comment]              { return comments }
func Events() OwnedRecords[IssueEvent]             { return events }
func Purges() StoreWideRecords[Purge]              { return purges }
func PlanReviews() OwnedRecords[PlanReview]        { return planReviews }
func ConfigApplies() StoreWideRecords[ConfigApply] { return configApplies }

var declared = NewRegistry(comments, events, purges, planReviews, configApplies)

var comments = OwnedByIssue(RecordSpec[Comment]{
	Name:   "comments",
	Noun:   "comment",
	Plural: "comments",
	Since:  1,
	Field:  func(e *Export) *[]Comment { return &e.Comments },
	Order:  CommentOrdering,
	Table:  "comments",
	Columns: []Column[Comment]{
		TextCol("id", "id", func(c Comment) string { return c.ID.Raw() }),
		TextCol("issue_id", "issue_id", func(c Comment) string { return c.IssueID.Raw() }),
		TextCol("body", "body", func(c Comment) string { return c.Body }),
		InstantCol("created_at", "created_at", func(c Comment) time.Time { return c.CreatedAt }),
		TextCol("created_by", "created_by", func(c Comment) string { return c.CreatedBy.Raw() }),
	},
	Key: []string{"id"},
	Decode: func(v Values) (Comment, error) {
		createdAt, err := v.Instant("created_at")
		return Comment{
			ID:        ID(v.Text("id")),
			IssueID:   ID(v.Text("issue_id")),
			Body:      v.Text("body"),
			CreatedAt: createdAt,
			CreatedBy: Text(v.Text("created_by")),
		}, err
	},
}, func(c Comment) ID { return c.IssueID })

var events = OwnedByIssue(RecordSpec[IssueEvent]{
	Name:   "events",
	Noun:   "issue event",
	Plural: "issue events",
	Since:  1,
	Field:  func(e *Export) *[]IssueEvent { return &e.Events },
	Order:  EventOrdering,
	Table:  "issue_events",
	Columns: []Column[IssueEvent]{
		TextCol("id", "id", func(e IssueEvent) string { return e.ID.Raw() }),
		TextCol("issue_id", "issue_id", func(e IssueEvent) string { return e.IssueID.Raw() }),
		NullableTextCol("action", "action", func(e IssueEvent) string { return e.Action }),
		TextCol("reason", "reason", func(e IssueEvent) string { return e.Reason.Raw() }),
		TextCol("actor", "actor", func(e IssueEvent) string { return e.Actor.Raw() }),
		InstantCol("created_at", "created_at", func(e IssueEvent) time.Time { return e.CreatedAt }),
		// The attribution is written exactly as the event carries it: a
		// restored event keeps the checkout that produced it, never the one
		// restoring it, since attribution is historical fact. Both halves are
		// nullable: an event recorded before attribution existed has neither.
		NullableTextCol("stream_id", "stream", func(e IssueEvent) string { return e.Attribution.Stream().Raw() }),
		NullableTextCol("workspace_id", "workspace", func(e IssueEvent) string { return e.Attribution.Workspace() }),
	},
	Key: []string{"id"},
	Decode: func(v Values) (IssueEvent, error) {
		createdAt, err := v.Instant("created_at")
		return IssueEvent{
			ID:        ID(v.Text("id")),
			IssueID:   ID(v.Text("issue_id")),
			Action:    v.Text("action"),
			Reason:    Text(v.Text("reason")),
			Actor:     Text(v.Text("actor")),
			CreatedAt: createdAt,
			// [LAW:single-enforcer] the half pair collapses where every
			// attribution is built.
			Attribution: NewAttribution(v.Text("stream_id"), v.Text("workspace_id")),
		}, err
	},
}, func(e IssueEvent) ID { return e.IssueID }, NestOf(NestSpec[IssueEvent, FieldChange]{
	Table:      "issue_event_changes",
	Collection: "event_changes",
	Parent:     "event_id",
	Columns: []Column[FieldChange]{
		TextCol("field", "field", func(c FieldChange) string { return c.Field }),
		NullableTextCol("from_value", "from", func(c FieldChange) string { return c.From }),
		NullableTextCol("to_value", "to", func(c FieldChange) string { return c.To }),
	},
	Key: []string{"event_id", "field"},
	// Every change passes here on its way into a table — a live mutation's
	// and a restored export's alike, in either engine — so a change naming no
	// field, or a second change to one field (the table's key), is refused for
	// each of them. [LAW:single-enforcer]
	Children: func(e IssueEvent) ([]FieldChange, error) {
		seen := map[string]bool{}
		for _, change := range e.Changes {
			if strings.TrimSpace(change.Field) == "" {
				return nil, errors.New("field name cannot be empty")
			}
			if seen[change.Field] {
				return nil, fmt.Errorf("field %q changes twice in one event", change.Field)
			}
			seen[change.Field] = true
		}
		return e.Changes, nil
	},
	Decode: func(v Values) (FieldChange, error) {
		return FieldChange{Field: v.Text("field"), From: v.Text("from_value"), To: v.Text("to_value")}, nil
	},
	Attach: func(e IssueEvent, changes []FieldChange) IssueEvent {
		e.Changes = changes
		return e
	},
}))

var purges = StoreWide(RecordSpec[Purge]{
	Name:   "purges",
	Noun:   "purge record",
	Plural: "purge records",
	Since:  4,
	Field:  func(e *Export) *[]Purge { return &e.Purges },
	Order:  purgeKeyOrder,
	Table:  "purges",
	Columns: []Column[Purge]{
		TextCol("issue_id", "issue_id", func(p Purge) string { return p.IssueID.Raw() }),
		InstantCol("issue_created_at", "issue_created_at", func(p Purge) time.Time { return p.IssueCreatedAt }),
		InstantCol("purged_at", "purged_at", func(p Purge) time.Time { return p.PurgedAt }),
		TextCol("purged_by", "purged_by", func(p Purge) string { return p.PurgedBy }),
	},
	Key: []string{"issue_id", "issue_created_at"},
	Decode: func(v Values) (Purge, error) {
		createdAt, err := v.Instant("issue_created_at")
		if err != nil {
			return Purge{}, err
		}
		purgedAt, err := v.Instant("purged_at")
		return Purge{IssueID: ID(v.Text("issue_id")), IssueCreatedAt: createdAt, PurgedAt: purgedAt, PurgedBy: v.Text("purged_by")}, err
	},
	// A purge set only ever grows — nothing un-purges — so two stores that
	// purged one ticket independently keep the earlier record, and a restore
	// keeps the store's records beside the export's.
}, Earliest(purgeOrder), UnionWithHeld)

var planReviews = OwnedByIssue(RecordSpec[PlanReview]{
	Name:   "plan_reviews",
	Noun:   "plan review",
	Plural: "plan reviews",
	Since:  5,
	Field:  func(e *Export) *[]PlanReview { return &e.PlanReviews },
	Order:  PlanReviewOrdering,
	Table:  "plan_reviews",
	Columns: []Column[PlanReview]{
		TextCol("id", "id", func(r PlanReview) string { return r.ID.Raw() }),
		TextCol("issue_id", "issue_id", func(r PlanReview) string { return r.IssueID.Raw() }),
		TextCol("plan_digest", "plan_digest", func(r PlanReview) string { return string(r.PlanDigest) }),
		TextCol("verdict", "verdict", func(r PlanReview) string { return string(r.Verdict) }),
		TextCol("laws", "laws", func(r PlanReview) string { return joinLaws(r.Laws) }),
		InstantCol("created_at", "created_at", func(r PlanReview) time.Time { return r.CreatedAt }),
		TextCol("created_by", "created_by", func(r PlanReview) string { return r.CreatedBy.Raw() }),
	},
	Key: []string{"id"},
	Decode: func(v Values) (PlanReview, error) {
		createdAt, err := v.Instant("created_at")
		return PlanReview{
			ID:         ID(v.Text("id")),
			IssueID:    ID(v.Text("issue_id")),
			PlanDigest: PlanDigest(v.Text("plan_digest")),
			Verdict:    PlanVerdict(v.Text("verdict")),
			Laws:       splitLaws(v.Text("laws")),
			CreatedAt:  createdAt,
			CreatedBy:  Text(v.Text("created_by")),
		}, err
	},
}, func(r PlanReview) ID { return r.IssueID })

var configApplies = StoreWide(RecordSpec[ConfigApply]{
	Name:   "config_applies",
	Noun:   "config apply",
	Plural: "config applies",
	Since:  6,
	Field:  func(e *Export) *[]ConfigApply { return &e.ConfigApplies },
	Order:  ConfigApplyOrdering,
	Table:  "config_applies",
	Columns: []Column[ConfigApply]{
		TextCol("id", "id", func(a ConfigApply) string { return a.ID.Raw() }),
		TextCol("content", "content", func(a ConfigApply) string { return a.Content }),
		TextCol("over_ids", "over", func(a ConfigApply) string { return joinIDs(a.Over) }),
		InstantCol("created_at", "created_at", func(a ConfigApply) time.Time { return a.CreatedAt }),
		TextCol("created_by", "created_by", func(a ConfigApply) string { return a.CreatedBy.Raw() }),
	},
	Key: []string{"id"},
	Decode: func(v Values) (ConfigApply, error) {
		createdAt, err := v.Instant("created_at")
		return ConfigApply{
			ID:        ID(v.Text("id")),
			Content:   v.Text("content"),
			Over:      splitIDs(v.Text("over_ids")),
			CreatedAt: createdAt,
			CreatedBy: Text(v.Text("created_by")),
		}, err
	},
	// An apply's id is minted once, by the store that applied it, so one id
	// held with two contents is a corrupt store, and neither side's content
	// may win silently. A restore lands the config that was in force when its
	// export was written; an export from before applies says nothing about
	// them, so the store's stay as they are.
}, Conflicting[ConfigApply](), ReplaceWhenCarried)

// joinIDs and splitIDs are the over_ids column's encoding: the ids joined by
// commas, which no apply id holds (storage.NewConfigApplyID); none is the
// empty text.
func joinIDs(ids []ID) string {
	raw := make([]string, len(ids))
	for i, id := range ids {
		raw[i] = id.Raw()
	}
	return strings.Join(raw, ",")
}

func splitIDs(column string) []ID {
	var ids []ID
	for _, raw := range strings.Split(column, ",") {
		if raw != "" {
			ids = append(ids, ID(raw))
		}
	}
	return ids
}

// joinLaws and splitLaws are the laws column's encoding: the tokens joined by
// commas, which ParseLaw keeps out of every token; no laws is the empty text.
func joinLaws(laws []Law) string {
	tokens := make([]string, len(laws))
	for i, law := range laws {
		tokens[i] = string(law)
	}
	return strings.Join(tokens, ",")
}

func splitLaws(column string) []Law {
	laws := []Law{}
	for _, token := range strings.Split(column, ",") {
		if token != "" {
			laws = append(laws, Law(token))
		}
	}
	return laws
}

// EventOrdering is the total order over events lit means by "newer", and the
// order history is read and exported in, by every engine: oldest first by the
// INSTANT a stamp denotes, ties broken by event id ascending — arbitrary, but
// total and stable, which is what a predicate reading "the latest" needs.
// Claims and phases both read the latest of an issue's events, and the
// declaration orders history by it, so all three agree about which event that
// is; an engine sorting history some other way is a second home for the rule.
// Comparing instants is what the rule means: a spelling that trims trailing
// zeros lets the earlier of two instants render as the shorter string and sort
// after the later one, so no engine orders by the text it stores.
// [LAW:one-source-of-truth] [LAW:single-enforcer]
func EventOrdering(a, b IssueEvent) int { return byRecency(a.CreatedAt, a.ID, b.CreatedAt, b.ID) }

// PlanReviewOrdering and CommentOrdering are EventOrdering's rule, for the
// same reason. An issue's detail and an export carry its reviews and comments
// in them.
func PlanReviewOrdering(a, b PlanReview) int {
	return byRecency(a.CreatedAt, a.ID, b.CreatedAt, b.ID)
}

func CommentOrdering(a, b Comment) int { return byRecency(a.CreatedAt, a.ID, b.CreatedAt, b.ID) }

// ConfigApplyOrdering is the same rule over config applies: the order an
// export carries them in, and the one InForce breaks a tie between applies of
// one generation by.
func ConfigApplyOrdering(a, b ConfigApply) int {
	return byRecency(a.CreatedAt, a.ID, b.CreatedAt, b.ID)
}

// byRecency is the order lit means by "newer" over records stamped with an
// instant and an id: oldest first by the instant, ties by id ascending.
// [LAW:no-shared-mutable-globals] the orderings are declarations, which no
// package can reassign.
func byRecency(aAt time.Time, aID ID, bAt time.Time, bID ID) int {
	return cmp.Or(aAt.Compare(bAt), cmp.Compare(aID, bID))
}

// purgeKeyOrder is the order an export carries purge records in: by issue id,
// then birth.
func purgeKeyOrder(a, b Purge) int {
	return cmp.Or(strings.Compare(a.IssueID.Raw(), b.IssueID.Raw()), a.IssueCreatedAt.Compare(b.IssueCreatedAt))
}

// Clone is the row; a comment shares no slice.
func (c Comment) Clone() Comment { return c }

// Clone is the record; a purge record shares no slice.
func (p Purge) Clone() Purge { return p }

// Clone is the review with its own laws.
func (r PlanReview) Clone() PlanReview {
	r.Laws = slices.Clone(r.Laws)
	return r
}

// Clone is the event with its own changes.
func (e IssueEvent) Clone() IssueEvent {
	e.Changes = slices.Clone(e.Changes)
	return e
}
