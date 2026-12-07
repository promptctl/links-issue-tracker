package storage

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// sortKeys is the closed set of keys a listing may be ordered by, and the
// contract's statement of what each one orders, written as the comparison
// itself.
//
// Every key orders the issue's own recorded value except two. "status" orders
// the DERIVED lifecycle state — the same reading the status FILTER takes, so
// one listing means one thing by the word. [LAW:one-source-of-truth] A
// container holds no stored status; its state is a reading of its children, so
// ordering on a column would file every container at an end of the listing
// whatever state it derives to. "rank" orders by tree order
// ([RankAncestry.Compare]), because an issue's own key is comparable only
// within its frame. Text compares byte-wise and a time by the instant it
// denotes — never by a collation, nor by the spelling an engine stores.
//
// The table belongs to the contract rather than to each engine because an
// engine has nothing left to decide by the time it runs: every comparison
// reads a hydrated [model.Issue] or the ancestry, and the engine has built
// both already. A copy per engine would be one text twice, and a defect copied
// into both passes the differential check on both, so the copies would buy
// drift and no proof. What each key reads is pinned instead by the conformance
// suite, against literal orders. internal/storage/memory's package doc states
// where this falls from the engines' side.
func sortKeys(ancestry RankAncestry, set model.StatusSet) map[string]func(a, b model.Issue) int {
	return map[string]func(a, b model.Issue) int{
		"id":         func(a, b model.Issue) int { return cmp.Compare(a.ID, b.ID) },
		"title":      func(a, b model.Issue) int { return cmp.Compare(a.Title.Raw(), b.Title.Raw()) },
		"status":     func(a, b model.Issue) int { return compareStatus(set, a, b) },
		"priority":   func(a, b model.Issue) int { return cmp.Compare(a.Priority, b.Priority) },
		"rank":       ancestry.Compare,
		"type":       func(a, b model.Issue) int { return cmp.Compare(string(a.IssueType), string(b.IssueType)) },
		"topic":      func(a, b model.Issue) int { return cmp.Compare(a.Topic.Raw(), b.Topic.Raw()) },
		"assignee":   func(a, b model.Issue) int { return cmp.Compare(a.Assignee.Raw(), b.Assignee.Raw()) },
		"created_at": func(a, b model.Issue) int { return a.CreatedAt.Compare(b.CreatedAt) },
		"updated_at": func(a, b model.Issue) int { return a.UpdatedAt.Compare(b.UpdatedAt) },
	}
}

// IssueOrdering folds a listing's sort specs into the single comparison
// [IssueReader.ListIssues] promises to order by: each spec reads its key from
// [sortKeys], no specs is rank ascending, and id ascending is the last key
// always. The ancestry is the one input an engine supplies, because tree order
// reads the keys of containers the listing may have filtered out.
//
// Those rules are the contract's own — normative, not something an engine
// discovers — so an engine implementing them privately is one rule keeping two
// homes, free to drift the moment either is edited alone.
// [LAW:one-source-of-truth]
//
// An unsupported field is an error rather than an ordering nobody asked for,
// and what comes back is a comparator — a value that cannot exist until the
// specs have been checked. [LAW:parse-dont-validate]
func IssueOrdering(specs []SortSpec, ancestry RankAncestry, set model.StatusSet) (func(a, b model.Issue) int, error) {
	if len(specs) == 0 {
		specs = []SortSpec{{Field: "rank"}}
	}
	keys := sortKeys(ancestry, set)
	compares := make([]func(a, b model.Issue) int, 0, len(specs)+1)
	for _, spec := range specs {
		field := strings.ToLower(strings.TrimSpace(spec.Field))
		compare, ok := keys[field]
		if !ok {
			return nil, model.ValidationError{Message: fmt.Sprintf("unsupported sort field %q", spec.Field)}
		}
		if spec.Desc {
			ascending := compare
			compare = func(a, b model.Issue) int { return -ascending(a, b) }
		}
		compares = append(compares, compare)
	}
	compares = append(compares, func(a, b model.Issue) int { return cmp.Compare(a.ID, b.ID) })
	return func(a, b model.Issue) int {
		for _, compare := range compares {
			if result := compare(a, b); result != 0 {
				return result
			}
		}
		return 0
	}, nil
}

// RelationOrdering is the order an export, [IssueReader.GetIssueDetail] and
// [RelationStore.ListRelationsForIssue] carry relations in: oldest first by the
// instant, ties by the edge's identity — source, target, type — since a
// relation has no id of its own.
//
// An export's order is part of its content: backup restore's guard compares
// the digests of two exports, so a tie left to the engine could change the
// digest of an unchanged store.
func RelationOrdering(a, b model.Relation) int {
	return cmp.Or(
		a.CreatedAt.Compare(b.CreatedAt),
		cmp.Compare(a.SrcID, b.SrcID),
		cmp.Compare(a.DstID, b.DstID),
		cmp.Compare(string(a.Type), string(b.Type)),
	)
}

// compareStatus orders by category as work moves through them, then by the
// status set's declared order within a category; an epic, which holds no
// status, sorts first within its derived category.
func compareStatus(set model.StatusSet, a, b model.Issue) int {
	categories := model.Categories()
	if c := cmp.Compare(slices.Index(categories, a.Category()), slices.Index(categories, b.Category())); c != 0 {
		return c
	}
	return cmp.Compare(set.Order(a.StatusName()), set.Order(b.StatusName()))
}
