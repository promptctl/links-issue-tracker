package storage

import (
	"strings"
	"testing"
	"time"
)

// Every example the reference prints is a selector the grammar reads, so the
// help never teaches one a listing refuses.
func TestEverySelectorExampleParses(t *testing.T) {
	for _, example := range SelectorExamples {
		if _, err := ParseSelector(example.Text, time.Now()); err != nil {
			t.Errorf("example %q does not parse: %v", example.Text, err)
		}
	}
}

// A value its field's own parser reads as no value is the empty value, which
// no row holds, so the grammar refuses it and names the path that reads
// nothing, as it does a value left empty.
func TestAValueTheDomainReadsAsNothingIsRefused(t *testing.T) {
	for _, text := range []string{`assignee=" "`, `lane=" "`} {
		_, err := ParseSelector(text, time.Now())
		if err == nil || !strings.Contains(err.Error(), "has an empty value") {
			t.Errorf("ParseSelector(%s) error = %v, want the empty-value refusal", text, err)
		}
	}
}
