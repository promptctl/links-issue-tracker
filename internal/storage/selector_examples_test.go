package storage

import (
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/selector"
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

// A topic is compared in the spelling the store holds, which a restore or an
// older lit may have written outside the length a new topic is minted within,
// so no stored topic is one a selector cannot name.
func TestATopicIsComparedInTheSpellingTheStoreHolds(t *testing.T) {
	for text, want := range map[string]string{"topic=ab": "ab", `topic="Rank Order"`: "rank-order", "topic=" + strings.Repeat("x", 40): strings.Repeat("x", 40)} {
		sel, err := ParseSelector(text, time.Now())
		if err != nil {
			t.Errorf("ParseSelector(%s) error = %v", text, err)
			continue
		}
		if got := sel.Atoms()[0].Test().(selector.Match).Values; len(got) != 1 || got[0] != want {
			t.Errorf("ParseSelector(%s) compares %v, want %q", text, got, want)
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
