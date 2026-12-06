package storage_test

import (
	"errors"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// An apply is refused unless the store holds the config it was decided
// against, and a store whose schema predates applies takes none even when
// the request read that.
func TestConfigApplyOfRefusesWhatItWasNotDecidedAgainst(t *testing.T) {
	content, err := config.Check([]byte("[sync]\ncadence = \"on-push\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	applied := model.ConfigApplied{Apply: model.ConfigApply{ID: "cfg-a", Content: "x"}}
	for _, tc := range []struct {
		name       string
		held, over model.ConfigInForce
		want       error
		wantOver   model.ID
	}{
		{"over the defaults", model.ConfigDefaults{}, model.ConfigDefaults{}, nil, ""},
		{"over the apply in force", applied, applied, nil, "cfg-a"},
		{"over the defaults, an apply in force", applied, model.ConfigDefaults{}, storage.ConfigChangedError{}, ""},
		{"over an apply, none in force", model.ConfigDefaults{}, applied, storage.ConfigChangedError{}, ""},
		{"a schema that predates applies", model.ConfigPredatesApplies{}, model.ConfigPredatesApplies{}, storage.ConfigNotHeldError{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apply, err := storage.ConfigApplyOf(tc.held, storage.ApplyConfigInput{Content: content, By: "ada", Over: tc.over})
			switch want := tc.want.(type) {
			case nil:
				if err != nil || apply.Over != tc.wantOver || apply.Content != string(content.Content()) {
					t.Fatalf("ConfigApplyOf() = %+v, %v; want the content over %q", apply, err, tc.wantOver)
				}
			case storage.ConfigChangedError:
				if !errors.As(err, &want) {
					t.Fatalf("ConfigApplyOf() error = %v, want ConfigChangedError", err)
				}
			case storage.ConfigNotHeldError:
				if !errors.As(err, &want) {
					t.Fatalf("ConfigApplyOf() error = %v, want ConfigNotHeldError", err)
				}
			}
		})
	}
}
