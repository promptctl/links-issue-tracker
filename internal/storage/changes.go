package storage

import (
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// StatusChanges is the history rows of a move on the status axis: the status
// and the whole close payload, so a reopen's clearing of it reads in history as
// plainly as the close that set it. A row appears only for a column that
// moved; a reclaim that keeps the status writes none.
// [LAW:single-enforcer] every engine records a transition and a settle through
// this one diff, so both write one history for one move.
func StatusChanges(before, after model.Issue) []model.FieldChange {
	var changes []model.FieldChange
	if before.StatusValue() != after.StatusValue() {
		changes = append(changes, model.FieldChange{Field: "status", From: before.StatusValue(), To: after.StatusValue()})
	}
	changes = appendOptional(changes, "closed_at", before.ClosedAtValue(), after.ClosedAtValue(), timeEqual, formatTime)
	changes = appendOptional(changes, "resolution", before.ResolutionValue(), after.ResolutionValue(), valueEqual, formatResolution)
	return appendOptional(changes, "redirect_target", before.RedirectTargetValue(), after.RedirectTargetValue(), valueEqual, formatString)
}

// RetentionChanges is the history rows of a move on the retention axis, as the
// timestamp pair the axis projects to, so history spells it as an export does.
// [LAW:single-enforcer]
func RetentionChanges(before, after model.Retention) []model.FieldChange {
	priorArchived, priorDeleted := model.RetentionTimestamps(before)
	nextArchived, nextDeleted := model.RetentionTimestamps(after)
	changes := appendOptional(nil, "archived_at", priorArchived, nextArchived, timeEqual, formatTime)
	return appendOptional(changes, "deleted_at", priorDeleted, nextDeleted, timeEqual, formatTime)
}

// appendOptional appends field's row when an optional value moved. Two absent
// values are equal, absence renders as the empty string, and absence is never
// conflated with a present zero: "there was no resolution" and "the resolution
// was empty" stay two readings of history.
func appendOptional[T any](changes []model.FieldChange, field string, before, after *T, equal func(T, T) bool, format func(T) string) []model.FieldChange {
	if before == nil && after == nil || before != nil && after != nil && equal(*before, *after) {
		return changes
	}
	return append(changes, model.FieldChange{Field: field, From: formatOptional(before, format), To: formatOptional(after, format)})
}

func formatOptional[T any](value *T, format func(T) string) string {
	if value == nil {
		return ""
	}
	return format(*value)
}

func timeEqual(a, b time.Time) bool              { return a.Equal(b) }
func valueEqual[T comparable](a, b T) bool       { return a == b }
func formatTime(t time.Time) string              { return t.Format(time.RFC3339Nano) }
func formatResolution(r model.Resolution) string { return string(r) }
func formatString(s string) string               { return s }
