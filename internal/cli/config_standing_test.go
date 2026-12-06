package cli

import (
	"reflect"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config/configtest"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

func appliedContent(content string) model.ConfigInForce {
	return model.ConfigApplied{Apply: model.ConfigApply{ID: "cfg-1", Content: content}}
}

// How the file stands is a function of the working file, HEAD's file and the
// config in force alone, for every combination that can occur.
func TestStandingOfEveryCombination(t *testing.T) {
	const content = "[sync]\ncadence = \"on-push\"\n"
	committed := configFile{working: true, committed: true, content: []byte(content)}
	for _, tc := range []struct {
		name string
		file configFile
		held model.ConfigInForce
		want standing
	}{
		{"no file, the defaults", configFile{}, model.ConfigDefaults{}, standingAgrees},
		{"no file, an apply in force", configFile{}, appliedContent(content), standingNoFile},
		{"a new file HEAD does not hold", configFile{working: true}, model.ConfigDefaults{}, standingUncommitted},
		{"a new file beside an apply", configFile{working: true}, appliedContent(content), standingUncommitted},
		{"committed, the defaults in force", committed, model.ConfigDefaults{}, standingNotApplied},
		{"committed and in force", committed, appliedContent(content), standingAgrees},
		{"committed, another config in force", committed, appliedContent("[sync]\nreceive = false\n"), standingNotApplied},
		{"committed and edited", configFile{working: true, committed: true, content: []byte(content), differs: true}, appliedContent(content), standingUncommitted},
		{"committed and deleted, an apply in force", configFile{committed: true, content: []byte(content), differs: true}, appliedContent(content), standingUncommitted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := standingOf(tc.file, tc.held)
			if got != tc.want {
				t.Fatalf("standingOf() = %s, want %s", got.name(), tc.want.name())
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
	committed := func(content string) configFile {
		return configFile{working: true, committed: true, content: []byte(content)}
	}
	for _, tc := range []struct {
		name   string
		file   configFile
		held   model.ConfigInForce
		want   string
		faults []string
	}{
		{"missing", configFile{}, model.ConfigDefaults{}, "refused", []string{"does not exist"}},
		{"not committed", configFile{working: true}, model.ConfigDefaults{}, "refused", []string{"is not committed"}},
		{"changed since HEAD", configFile{working: true, committed: true, content: []byte(good), differs: true}, model.ConfigDefaults{}, "refused", []string{"has changes since HEAD"}},
		{"every fault in the content", committed(bad), model.ConfigDefaults{}, "refused", []string{"snapshot.retention_budget", "sync.cadence", `"sync.future"`}},
		{"changed and faulty", configFile{working: true, committed: true, content: []byte(bad), differs: true}, model.ConfigDefaults{}, "refused", []string{"has changes since HEAD", "snapshot.retention_budget", "sync.cadence", `"sync.future"`}},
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
				if tc.want != "apply" || string(got.content.Content()) != string(tc.file.content) {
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
	if got := decideInit(configFile{}); !reflect.DeepEqual(got, applyAlreadyInForce{}) {
		t.Fatalf("decideInit(no file) = %#v, want nothing to apply", got)
	}
	if got, ok := decideInit(configFile{working: true, committed: true, content: []byte("[sync]\nreceive = false\n")}).(applyContent); !ok {
		t.Fatalf("decideInit(a committed file) = %#v, want it applied", got)
	}
	if got, ok := decideInit(configFile{working: true}).(applyRefused); !ok || len(got.faults) != 1 {
		t.Fatalf("decideInit(an uncommitted file) = %#v, want it refused", got)
	}
}

// Init applies content only into a store holding no apply: a store that holds
// one keeps it, and every other decision stands whatever the store holds.
func TestDecideInitOver(t *testing.T) {
	content := applyContent{content: configtest.Project(t, "[sync]\nreceive = false\n")}
	refused := applyRefused{faults: []string{"a fault"}}
	held := model.ConfigApplied{Apply: model.ConfigApply{ID: "cfg-held", Content: "[sync]\nreceive = true\n"}}
	for _, tc := range []struct {
		name     string
		decision applyDecision
		held     model.ConfigInForce
		want     applyDecision
	}{
		{"content over an apply is kept out", content, held, applyKept{held: held}},
		{"content over the defaults is applied", content, model.ConfigDefaults{}, content},
		{"content over a schema predating applies is applied", content, model.ConfigPredatesApplies{}, content},
		{"a refusal over an apply stands", refused, held, refused},
		{"no file over an apply stands", applyAlreadyInForce{}, held, applyAlreadyInForce{}},
	} {
		if got := decideInitOver(tc.decision, tc.held); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: decideInitOver = %#v, want %#v", tc.name, got, tc.want)
		}
	}
}
