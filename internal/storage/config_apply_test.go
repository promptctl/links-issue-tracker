package storage_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// An apply is decided over every head of the store, and is refused unless
// the store holds the config it was decided against, naming both applies when
// they share a content; a store whose schema predates applies takes none even
// when the request read that.
func TestConfigApplyOfRefusesWhatItWasNotDecidedAgainst(t *testing.T) {
	content, faults := config.Check([]byte("[sync]\ncadence = \"on-push\"\n"))
	if faults != nil {
		t.Fatal(faults)
	}
	older := model.ConfigApply{ID: "cfg-a", Content: "x"}
	applied := model.ConfigApplied{Apply: older}
	concurrent := model.ConfigApplied{Apply: model.ConfigApply{ID: "cfg-b", Content: "x"}}
	for _, tc := range []struct {
		name          string
		held, against model.ConfigInForce
		heads         []model.ConfigApply
		want          error
		wantOver      []model.ID
	}{
		{"over the defaults", model.ConfigDefaults{}, model.ConfigDefaults{}, nil, nil, nil},
		{"over the apply in force", applied, applied, []model.ConfigApply{older}, nil, []model.ID{"cfg-a"}},
		{"over two concurrent heads", concurrent, concurrent, []model.ConfigApply{older, concurrent.Apply}, nil, []model.ID{"cfg-a", "cfg-b"}},
		{"over the defaults, an apply in force", applied, model.ConfigDefaults{}, []model.ConfigApply{older}, storage.ConfigChangedError{}, nil},
		{"over an apply, none in force", model.ConfigDefaults{}, applied, nil, storage.ConfigChangedError{}, nil},
		{"over another apply of one content", concurrent, applied, []model.ConfigApply{older, concurrent.Apply}, storage.ConfigChangedError{}, nil},
		{"a schema that predates applies", model.ConfigPredatesApplies{}, model.ConfigPredatesApplies{}, nil, storage.ConfigNotHeldError{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apply, err := storage.ConfigApplyOf(tc.held, tc.heads, storage.ApplyConfigInput{Content: content, By: "ada", Against: tc.against})
			switch want := tc.want.(type) {
			case nil:
				if err != nil || !slices.Equal(apply.Over, tc.wantOver) || apply.Content != string(content.Content()) {
					t.Fatalf("ConfigApplyOf() = %+v, %v; want the content over %q", apply, err, tc.wantOver)
				}
			case storage.ConfigChangedError:
				if !errors.As(err, &want) {
					t.Fatalf("ConfigApplyOf() error = %v, want ConfigChangedError", err)
				}
				for _, named := range []model.ConfigInForce{tc.held, tc.against} {
					if applied, ok := named.(model.ConfigApplied); ok && !strings.Contains(err.Error(), applied.Apply.ID.Raw()) {
						t.Fatalf("ConfigApplyOf() error = %v, want it to name apply %s", err, applied.Apply.ID)
					}
				}
			case storage.ConfigNotHeldError:
				if !errors.As(err, &want) {
					t.Fatalf("ConfigApplyOf() error = %v, want ConfigNotHeldError", err)
				}
			}
		})
	}
}
