package storage

import (
	"fmt"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// ParseSortSpecs turns a comma-separated sort expression (e.g.
// "rank:asc,updated_at:desc") into the ordered SortSpec list ListIssues consumes.
// A bare field ("rank") defaults to ascending; an unrecognized direction is
// rejected. An empty or whitespace-only expression yields no specs; a blank
// segment in a non-empty one ("rank,") is refused, since dropping it would
// read a typo as a shorter sort. [LAW:no-silent-failure]
//
// [LAW:one-source-of-truth] This is THE parser from sort expression to
// []SortSpec, beside the type it builds.
func ParseSortSpecs(input string) ([]SortSpec, error) {
	if strings.TrimSpace(input) == "" {
		return nil, nil
	}
	var out []SortSpec
	for _, part := range strings.Split(input, ",") {
		spec := strings.TrimSpace(part)
		if spec == "" {
			return nil, model.ValidationError{Message: fmt.Sprintf("sort %q has an empty field; name a field in every slot, e.g. rank:asc,updated_at:desc", input)}
		}
		field := spec
		desc := false
		if strings.Contains(spec, ":") {
			chunks := strings.SplitN(spec, ":", 2)
			field = strings.TrimSpace(chunks[0])
			direction := strings.ToLower(strings.TrimSpace(chunks[1]))
			switch direction {
			case "asc":
				desc = false
			case "desc":
				desc = true
			default:
				// [LAW:no-silent-failure] An unrecognized direction is a typo, not
				// an implicit default — reject it so a bad sort never silently
				// reorders results.
				return nil, model.ValidationError{Message: fmt.Sprintf("unsupported sort direction %q", direction)}
			}
		}
		out = append(out, SortSpec{Field: field, Desc: desc})
	}
	return out, nil
}
