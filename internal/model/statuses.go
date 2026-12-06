package model

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/pelletier/go-toml/v2"

	"github.com/promptctl/links-issue-tracker/internal/model/lifecycle"
)

type (
	Category      = lifecycle.Category
	StatusName    = lifecycle.StatusName
	StatusSet     = lifecycle.StatusSet
	StatusCarrier = lifecycle.StatusCarrier
)

const (
	CategoryNotStarted = lifecycle.NotStarted
	CategoryActive     = lifecycle.Active
	CategoryFinished   = lifecycle.Finished
)

var (
	Categories      = lifecycle.Categories
	ParseCategory   = lifecycle.ParseCategory
	ParseStatusName = lifecycle.ParseStatusName
	NewStatusSet    = lifecycle.NewStatusSet
	DefaultStatuses = lifecycle.DefaultStatuses
)

// statusesKeys is every key the [statuses] section holds, a fresh slice per
// call so no caller can widen it.
func statusesKeys() []string { return []string{"not_started", "active", "finished", "renamed_from"} }

// StatusesOf is the status set a project config's content defines: its
// [statuses] section, or the default set when it has none. It is the one judge
// of that section, and it sits beside the model so every reader of a config in
// force (an engine, an export's decoder, `lit config apply`'s check) reads
// statuses through it. A present section replaces the default set whole.
// [LAW:single-enforcer] [LAW:parse-dont-validate]
func StatusesOf(content []byte) (StatusSet, error) {
	var doc map[string]any
	if err := toml.Unmarshal(content, &doc); err != nil {
		return StatusSet{}, fmt.Errorf("statuses: the config is not TOML: %w", err)
	}
	raw, present := doc["statuses"]
	if !present {
		return DefaultStatuses(), nil
	}
	section, ok := raw.(map[string]any)
	if !ok {
		return StatusSet{}, fmt.Errorf("statuses must be a table, got %T", raw)
	}
	var faults []error
	for _, key := range slices.Sorted(maps.Keys(section)) {
		if !slices.Contains(statusesKeys(), key) {
			faults = append(faults, fmt.Errorf("statuses.%s is not a key lit reads (valid: not_started, active, finished, renamed_from)", key))
		}
	}
	names := func(key string) []string {
		list, err := stringList(section[key])
		if err != nil {
			faults = append(faults, fmt.Errorf("statuses.%s: %w", key, err))
		}
		return list
	}
	notStarted, active, finished := names("not_started"), names("active"), names("finished")
	renamed := map[string][]string{}
	if raw, present := section["renamed_from"]; present {
		table, ok := raw.(map[string]any)
		if !ok {
			faults = append(faults, fmt.Errorf("statuses.renamed_from must be a table of new name = [old names], got %T", raw))
		}
		for _, name := range slices.Sorted(maps.Keys(table)) {
			list, err := stringList(table[name])
			if err != nil {
				faults = append(faults, fmt.Errorf("statuses.renamed_from.%s: %w", name, err))
			}
			renamed[name] = list
		}
	}
	if len(faults) > 0 {
		return StatusSet{}, errors.Join(faults...)
	}
	return NewStatusSet(notStarted, active, finished, renamed)
}

// stringList is a TOML value that must be an array of strings; absent is the
// empty list, which NewStatusSet refuses for a category.
func stringList(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("must be an array of status names, got %T", raw)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		name, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("must be an array of status names, holds %#v", item)
		}
		out = append(out, name)
	}
	return out, nil
}
