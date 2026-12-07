package model

import "time"

// NextEventInstant is the instant an event written at now takes when newest is
// the newest instant in the history it was written against: now, unless newest
// is at or after it, and then the instant just past newest. No history is the
// zero time, which is before every clock in use. It is a hybrid logical clock:
// the wall clock, held back from ever running behind the history a write
// observed. EventOrdering orders by the stamp, so a clone whose clock runs
// behind would otherwise write an event that sorts before history it already
// synced and planned against, and the lane holder would be read off the older
// event. The nanosecond step also parts a write from an
// event stamped at the same instant, which the id tie-break orders arbitrarily.
// [LAW:single-enforcer] the one statement of the rule both engines stamp by.
func NextEventInstant(now, newest time.Time) time.Time {
	if newest.Before(now) {
		return now
	}
	return newest.Add(time.Nanosecond)
}

// NewestInstant is the latest instant in events, whichever order they arrive
// in, and the zero time for none.
func NewestInstant(events []IssueEvent) time.Time {
	var newest time.Time
	for _, event := range events {
		if event.CreatedAt.After(newest) {
			newest = event.CreatedAt
		}
	}
	return newest
}
