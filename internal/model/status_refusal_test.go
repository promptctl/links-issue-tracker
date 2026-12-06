package model

import (
	"errors"
	"testing"
)

// A move to a status the set lacks, and a move across categories, are
// refused for the command as issued: no rerun of it can succeed, so both
// classify as refusals, never as a fault worth retrying.
func TestAMoveTheSetCannotMakeIsARefusal(t *testing.T) {
	for _, err := range []error{
		UnknownStatusError{Name: "qa", Set: DefaultStatuses()},
		CategoryMoveError{From: "open", To: "impl", FromCategory: CategoryNotStarted, ToCategory: CategoryActive},
	} {
		var refusal Refusal
		if !errors.As(err, &refusal) {
			t.Errorf("%T is not a Refusal", err)
		}
	}
}
