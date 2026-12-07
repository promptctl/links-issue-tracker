package storage

import (
	"errors"
	"slices"
	"testing"
)

// A store is writable exactly when the lit may write it: a schema at or below
// the lit's support always, and a newer one while its shape holds what the lit
// reads and its minimum writer schema is one the lit supports. Its version
// alone never makes it read-only, and each reason it is not writable is
// named, in one wording.
func TestAStoreIsWritableUnlessItsShapeOrMinimumWriterSaysOtherwise(t *testing.T) {
	t.Parallel()
	const max = 12
	newer := func(op Operability) Operability {
		op.Schema, op.MaxSupported = max+1, max
		return op
	}
	for _, tc := range []struct {
		name     string
		op       Operability
		ahead    bool
		writable bool
		reasons  []string
	}{
		{"a store this lit never read", Operability{}, false, true, nil},
		{"a store at the lit's schema", Operability{Schema: max, MaxSupported: max}, false, true, nil},
		{"a store below the lit's schema", Operability{Schema: max - 3, MaxSupported: max}, false, true, nil},
		{"a newer store declaring no minimum writer", newer(Operability{}), true, true, nil},
		{"a newer store whose minimum writer is the lit's schema", newer(Operability{MinWriterSchema: max}), true, true, nil},
		{"a newer store whose minimum writer is above the lit's schema", newer(Operability{MinWriterSchema: max + 1}), true, false,
			[]string{"its minimum writer schema is 13, a write rule this binary predates"}},
		{"a newer store whose minimum writer cannot be read", newer(Operability{MinWriterSchemaErr: errors.New("not a version")}), true, false,
			[]string{"its minimum writer schema cannot be read (not a version)"}},
		{"a newer store lacking what the lit reads", newer(Operability{MissingShape: []string{"issues.title", "labels"}}), true, false,
			[]string{"its schema lacks tables or columns this binary reads: issues.title, labels"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.op.Ahead(); got != tc.ahead {
				t.Errorf("Ahead() = %v, want %v", got, tc.ahead)
			}
			if got := tc.op.Writable(); got != tc.writable {
				t.Errorf("Writable() = %v, want %v", got, tc.writable)
			}
			if got := tc.op.Reasons(); !slices.Equal(got, tc.reasons) {
				t.Errorf("Reasons() = %q, want %q", got, tc.reasons)
			}
			wantAhead := int64(0)
			if tc.ahead {
				wantAhead = tc.op.Schema
			}
			if got := tc.op.SchemaAhead(); got != wantAhead {
				t.Errorf("SchemaAhead() = %d, want %d", got, wantAhead)
			}
		})
	}
}

// The step-back is offered only when a contract's minimum writer schema is
// what locks the lit out: a contract above the lit's support with the minimum
// writer above it too. An unreadable minimum, or a minimum the lit supports,
// offers none, whatever contracts the store holds.
func TestAStepBackIsOfferedOnlyWhenAContractLocksTheLitOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		op       Operability
		contract int64
		ok       bool
	}{
		{"a contract's minimum writer above support", Operability{Schema: 13, MaxSupported: 12, MinWriterSchema: 13, LockingContract: 13}, 13, true},
		{"a minimum writer above support with no contract above it", Operability{Schema: 13, MaxSupported: 12, MinWriterSchema: 13}, 0, false},
		{"a contract above support whose minimum writer the lit supports", Operability{Schema: 13, MaxSupported: 12, MinWriterSchema: 12, LockingContract: 13}, 13, false},
		{"an unreadable minimum writer", Operability{Schema: 13, MaxSupported: 12, MinWriterSchemaErr: errors.New("x"), LockingContract: 13}, 13, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contract, ok := tc.op.StepBack()
			if contract != tc.contract || ok != tc.ok {
				t.Errorf("StepBack() = (%d, %v), want (%d, %v)", contract, ok, tc.contract, tc.ok)
			}
		})
	}
}

// The event facts say why the lit may or may not write the store under the
// surface's prefix, with an empty shape recorded as an empty list, never
// null.
func TestOperabilityEventFactsSayWhyUnderThePrefix(t *testing.T) {
	t.Parallel()
	read := Operability{Schema: 13, MaxSupported: 12, MinWriterSchema: 13}.EventRecord("pull.remote_")
	if read["pull.remote_min_writer_schema"] != int64(13) || read["pull.remote_read_only"] != true ||
		read["pull.remote_min_writer_schema_error"].(*string) != nil {
		t.Errorf("read-only facts = %v", read)
	}
	if shape, ok := read["pull.remote_missing_shape"].([]string); !ok || shape == nil || len(shape) != 0 {
		t.Errorf("missing shape fact = %#v, want an empty list", read["pull.remote_missing_shape"])
	}
	unreadable := Operability{Schema: 13, MaxSupported: 12, MissingShape: []string{"labels"}, MinWriterSchemaErr: errors.New("x")}.EventRecord("m.")
	if !slices.Equal(unreadable["m.missing_shape"].([]string), []string{"labels"}) || *unreadable["m.min_writer_schema_error"].(*string) != "x" || unreadable["m.read_only"] != true {
		t.Errorf("unreadable facts = %v", unreadable)
	}
	if writable := (Operability{Schema: 12, MaxSupported: 12}).EventRecord("m."); writable["m.read_only"] != false {
		t.Errorf("writable facts = %v", writable)
	}
}

// A remote head the settle judged carries its verdict; one it could not judge
// is neither writable nor read-only, and says why, while the schema read
// before the judgement is still reported.
func TestAHeadNotJudgedHasNoVerdictAndSaysWhy(t *testing.T) {
	t.Parallel()
	ahead := Operability{Schema: 13, MaxSupported: 12}
	judged := JudgedHead(Operability{Schema: 13, MaxSupported: 12, MinWriterSchema: 13})
	if judged.Writable() || judged.SchemaAhead() != 13 {
		t.Errorf("judged read-only head: Writable() = %v, SchemaAhead() = %d", judged.Writable(), judged.SchemaAhead())
	}
	if verdict, err := judged.Verdict(); err != nil || verdict.MinWriterSchema != 13 {
		t.Errorf("judged head: Verdict() = (%+v, %v), want its verdict", verdict, err)
	}
	facts := judged.EventRecord("pull.remote_")
	if facts["pull.remote_read_only"] != true || facts["pull.remote_min_writer_schema"] != int64(13) ||
		facts["pull.remote_schema_ahead"] != int64(13) || facts["pull.remote_read_error"].(*string) != nil {
		t.Errorf("judged head facts = %v", facts)
	}
	if writable := (JudgedHead(ahead)); !writable.Writable() || writable.EventRecord("m.")["m.read_only"] != false {
		t.Errorf("judged writable head: Writable() = %v, facts = %v", writable.Writable(), writable.EventRecord("m."))
	}

	unjudged := UnjudgedHead(13, 12, errors.New("deadline exceeded"))
	if unjudged.Writable() || unjudged.SchemaAhead() != 13 {
		t.Errorf("head not judged: Writable() = %v, SchemaAhead() = %d", unjudged.Writable(), unjudged.SchemaAhead())
	}
	if verdict, err := unjudged.Verdict(); err == nil || err.Error() != "deadline exceeded" || verdict.Schema != 0 {
		t.Errorf("head not judged: Verdict() = (%+v, %v), want no verdict and the read's error", verdict, err)
	}
	facts = unjudged.EventRecord("pull.remote_")
	for _, key := range []string{"pull.remote_read_only", "pull.remote_min_writer_schema", "pull.remote_min_writer_schema_error", "pull.remote_missing_shape"} {
		if value, ok := facts[key]; !ok || value != nil {
			t.Errorf("head not judged: %s = %#v (present %v), want null", key, value, ok)
		}
	}
	if facts["pull.remote_schema_ahead"] != int64(13) || *facts["pull.remote_read_error"].(*string) != "deadline exceeded" {
		t.Errorf("head not judged facts = %v", facts)
	}
}
