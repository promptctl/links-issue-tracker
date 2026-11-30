package storage

import (
	"errors"
	"reflect"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

func TestParseSortSpecsReadsEachField(t *testing.T) {
	cases := []struct {
		input string
		want  []SortSpec
	}{
		{"", nil},
		{"  ", nil},
		{"rank", []SortSpec{{Field: "rank"}}},
		{"rank:asc, updated_at:DESC", []SortSpec{{Field: "rank"}, {Field: "updated_at", Desc: true}}},
	}
	for _, tc := range cases {
		got, err := ParseSortSpecs(tc.input)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ParseSortSpecs(%q) = %v, %v; want %v", tc.input, got, err, tc.want)
		}
	}
}

// A direction it does not know, or a slot with no field, is a typo refused
// rather than read as some other sort.
func TestParseSortSpecsRefusesWhatItCannotRead(t *testing.T) {
	for _, input := range []string{"rank:sideways", "rank,", ",rank", "rank,,updated_at"} {
		_, err := ParseSortSpecs(input)
		var invalid model.ValidationError
		if !errors.As(err, &invalid) {
			t.Errorf("ParseSortSpecs(%q) error = %v, want a model.ValidationError", input, err)
		}
	}
}
