package cli

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/config/configtest"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

func appliedContent(content string) model.ConfigInForce {
	return model.ConfigApplied{Apply: model.ConfigApply{ID: "cfg-1", Content: content}}
}

// How the file stands is a function of the working file, HEAD's file and the
// config in force alone, for every combination that can occur.
func TestStandingOfEveryCombination(t *testing.T) {
	const content = "[sync]\ncadence = \"on-push\"\n"
	committed := fileCommitted{content: []byte(content)}
	for _, tc := range []struct {
		name string
		file configFile
		held model.ConfigInForce
		want standing
	}{
		{"no file, the defaults", fileAbsent{}, model.ConfigDefaults{}, standingAgrees},
		{"no file, an apply in force", fileAbsent{}, appliedContent(content), standingNoFile},
		{"a new file HEAD does not hold", fileUncommitted{}, model.ConfigDefaults{}, standingUncommitted},
		{"a new file beside an apply", fileUncommitted{}, appliedContent(content), standingUncommitted},
		{"committed, the defaults in force", committed, model.ConfigDefaults{}, standingNotApplied},
		{"committed and in force", committed, appliedContent(content), standingAgrees},
		{"committed, another config in force", committed, appliedContent("[sync]\nreceive = false\n"), standingNotApplied},
		{"committed and edited or deleted, the defaults in force", fileCommitted{content: []byte(content), differs: true}, model.ConfigDefaults{}, standingUncommitted},
		{"committed and edited or deleted, an apply in force", fileCommitted{content: []byte(content), differs: true}, appliedContent(content), standingUncommitted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.file.standing(tc.held)
			if got != tc.want {
				t.Fatalf("standing() = %s, want %s", got.name(), tc.want.name())
			}
			if owes := got.sentence() != ""; owes != (tc.want != standingAgrees) {
				t.Fatalf("%s owes a line = %v, want %v", got.name(), owes, tc.want != standingAgrees)
			}
		})
	}
}

// An apply refuses a file that is missing, not committed or changed since
// HEAD, names every fault in the committed content beside those, a key this
// lit does not read included, and changes nothing for the file in force.
func TestDecideApply(t *testing.T) {
	const good = "[sync]\ncadence = \"on-push\"\n"
	const bad = "[sync]\ncadence = \"hourly\"\nfuture = 1\n[snapshot]\nretention_budget = 0\n"
	committed := func(content string) fileCommitted {
		return fileCommitted{content: []byte(content)}
	}
	for _, tc := range []struct {
		name   string
		file   configFile
		held   model.ConfigInForce
		want   string
		faults []string
	}{
		{"missing", fileAbsent{}, model.ConfigDefaults{}, "refused", []string{"does not exist"}},
		{"not committed", fileUncommitted{}, model.ConfigDefaults{}, "refused", []string{"is not committed"}},
		{"changed since HEAD", fileCommitted{content: []byte(good), differs: true}, model.ConfigDefaults{}, "refused", []string{"has changes since HEAD"}},
		{"every fault in the content", committed(bad), model.ConfigDefaults{}, "refused", []string{"snapshot.retention_budget", "sync.cadence", `"sync.future"`}},
		{"changed and faulty", fileCommitted{content: []byte(bad), differs: true}, model.ConfigDefaults{}, "refused", []string{"has changes since HEAD", "snapshot.retention_budget", "sync.cadence", `"sync.future"`}},
		{"the file in force", committed(good), appliedContent(good), "already", nil},
		{"over the defaults", committed(good), model.ConfigDefaults{}, "apply", nil},
		{"over another apply", committed(good), appliedContent("[sync]\nreceive = false\n"), "apply", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			switch got := decideApply(tc.file, tc.held).(type) {
			case applyRefused:
				if tc.want != "refused" || len(got.faults) != len(tc.faults) {
					t.Fatalf("decideApply() refused %q, want %s naming %q", got.faults, tc.want, tc.faults)
				}
				for i, fault := range tc.faults {
					if !strings.Contains(got.faults[i], fault) {
						t.Errorf("fault %d = %q, want it to name %q", i, got.faults[i], fault)
					}
				}
			case applyAlreadyInForce:
				if tc.want != "already" {
					t.Fatalf("decideApply() changes nothing, want %s", tc.want)
				}
			case applyContent:
				if tc.want != "apply" || string(got.content.Content()) != string(tc.file.(fileCommitted).content) {
					t.Fatalf("decideApply() applies %q, want %s", got.content.Content(), tc.want)
				}
			}
		})
	}
}

// Init puts nothing in force for a checkout with no file, the committed file
// when apply would accept it, and refuses, naming every fault, what apply
// would refuse.
func TestDecideInit(t *testing.T) {
	if got := decideInit(fileAbsent{}); !reflect.DeepEqual(got, initNoFile{}) {
		t.Fatalf("decideInit(no file) = %#v, want nothing to apply", got)
	}
	if got, ok := decideInit(fileCommitted{content: []byte("[sync]\nreceive = false\n")}).(initContent); !ok {
		t.Fatalf("decideInit(a committed file) = %#v, want it applied", got)
	}
	if got, ok := decideInit(fileUncommitted{}).(initRefused); !ok || len(got.faults) != 1 {
		t.Fatalf("decideInit(an uncommitted file) = %#v, want it refused", got)
	}
}

// Init applies content only into a store holding no apply: a store that holds
// one keeps it, and every other decision stands whatever the store holds.
func TestDecideInitOver(t *testing.T) {
	content := initContent{content: configtest.Project(t, "[sync]\nreceive = false\n")}
	refused := initRefused{faults: []string{"a fault"}}
	held := model.ConfigApplied{Apply: model.ConfigApply{ID: "cfg-held", Content: "[sync]\nreceive = true\n"}}
	for _, tc := range []struct {
		name     string
		decision initDecision
		held     model.ConfigInForce
		want     initDecision
	}{
		{"content over an apply is kept out", content, held, initKept{held: held}},
		{"content over the defaults is applied", content, model.ConfigDefaults{}, content},
		{"content over a schema predating applies is applied", content, model.ConfigPredatesApplies{}, content},
		{"a refusal over an apply stands", refused, held, refused},
		{"no file over an apply stands", initNoFile{}, held, initNoFile{}},
	} {
		if got := decideInitOver(tc.decision, tc.held); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: decideInitOver = %#v, want %#v", tc.name, got, tc.want)
		}
	}
}

// unreadableConfigStore is a store whose config in force cannot be read.
type unreadableConfigStore struct{ storage.Store }

func (unreadableConfigStore) ConfigInForce(context.Context) (model.ConfigInForce, error) {
	return nil, errors.New("the store went away")
}

// A config in force the store cannot read is the backlog's config line,
// naming why, and config.standing_error on the event, not a failed backlog.
func TestTheBacklogLineNamesAConfigInForceTheStoreCannotRead(t *testing.T) {
	recorder := telemetry.Begin(telemetry.Event{})
	lines := configStandingLines(telemetry.With(context.Background(), recorder), Invocation{}, &app.App{Store: unreadableConfigStore{}})
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "config: could not tell how ") || !strings.Contains(lines[0], "the store went away") {
		t.Fatalf("lines = %q; want the one line naming the read that failed", lines)
	}
	if got, _ := recorder.Finish(telemetry.End{}).Facts["config.standing_error"].(*string); got == nil || !strings.Contains(*got, "the store went away") {
		t.Fatalf("config.standing_error = %v; want the read's error", got)
	}
}
