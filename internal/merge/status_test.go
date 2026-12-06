package merge

import (
	"reflect"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

const (
	// qaConfig defines an active `qa`.
	qaConfig = "[statuses]\nnot_started = [\"open\"]\nactive = [\"plan\", \"qa\"]\nfinished = [\"closed\"]\n"
	// reviewConfig renames qaConfig's `qa` to `review`.
	reviewConfig = "[statuses]\nnot_started = [\"open\"]\nactive = [\"plan\", \"review\"]\nfinished = [\"closed\"]\n\n[statuses.renamed_from]\nreview = [\"qa\"]\n"
	// blockedConfig keeps qaConfig's `qa` and adds `blocked`.
	blockedConfig = "[statuses]\nnot_started = [\"open\"]\nactive = [\"plan\", \"qa\", \"blocked\"]\nfinished = [\"closed\"]\n"
)

func configApply(id string, at time.Time, content string, over ...model.ConfigApply) model.ConfigApply {
	apply := model.ConfigApply{ID: model.ID(id), Content: content, CreatedAt: at, CreatedBy: "applier"}
	for _, o := range over {
		apply.Over = append(apply.Over, o.ID)
	}
	return apply
}

// ticketUnder is a leaf in status, hydrated under the status set content puts
// in force, as the side that wrote it under that config holds it.
func ticketUnder(t *testing.T, id model.ID, status model.StatusName, content string) model.Issue {
	t.Helper()
	set, err := model.StatusesOf([]byte(content))
	if err != nil {
		t.Fatalf("StatusesOf() error = %v", err)
	}
	issue, err := model.HydrateStatus(model.Issue{ID: id, Title: model.Text(id), IssueType: "task", CreatedAt: t0, UpdatedAt: t0}, model.StatusView{Value: status}, set)
	if err != nil {
		t.Fatalf("HydrateStatus(%q) error = %v", status, err)
	}
	return issue
}

func statusEvent(id string, issue model.ID, at time.Time, from, to string) model.IssueEvent {
	return model.IssueEvent{ID: model.ID(id), IssueID: issue, Action: "move", Actor: "dev", CreatedAt: at, Changes: []model.FieldChange{{Field: "status", From: from, To: to}}}
}

func mergedStatuses(t *testing.T, result MergeResult) map[model.ID]model.StatusName {
	t.Helper()
	out := map[model.ID]model.StatusName{}
	for _, issue := range provisional(t, result).Issues {
		out[issue.ID] = issue.StatusName()
	}
	return out
}

// A status both sides moved goes to the further category, whichever side
// holds it and whichever side's history is newer.
func TestThreeWayStatusBothMovedTakesTheFurtherCategory(t *testing.T) {
	base := model.Export{WorkspaceID: "wsA", Issues: []model.Issue{issueWithStatus(t, model.Issue{ID: "i1", IssueType: "task", CreatedAt: t0, UpdatedAt: t0}, "open")}}
	local := model.Export{WorkspaceID: "wsB", Issues: []model.Issue{issueWithStatus(t, model.Issue{ID: "i1", IssueType: "task", CreatedAt: t0, UpdatedAt: t0}, "closed")},
		Events: []model.IssueEvent{statusEvent("e-local", "i1", t1, "open", "closed")}}
	remote := model.Export{WorkspaceID: "wsA", Issues: []model.Issue{issueWithStatus(t, model.Issue{ID: "i1", IssueType: "task", CreatedAt: t0, UpdatedAt: t0}, "review")},
		Events: []model.IssueEvent{statusEvent("e-remote", "i1", t2, "open", "review")}}
	if got := mergedStatuses(t, mustThreeWay(t, model.Declared(), base, local, remote))["i1"]; got != "closed" {
		t.Fatalf("finished on one side, active (newer) on the other: merged %q, want closed", got)
	}
	if got := mergedStatuses(t, mustThreeWay(t, model.Declared(), base, remote, local))["i1"]; got != "closed" {
		t.Fatalf("swapped sides: merged %q, want closed", got)
	}
}

// Within one category the side whose newest status event is newer wins, even
// against the workspace tiebreak, which would pick the other side.
func TestThreeWayStatusSameCategoryTakesTheNewerStatusEvent(t *testing.T) {
	ticket := func(status model.StatusName) model.Issue {
		return issueWithStatus(t, model.Issue{ID: "i1", IssueType: "task", CreatedAt: t0, UpdatedAt: t0}, status)
	}
	base := model.Export{Issues: []model.Issue{ticket("open")}}
	for _, tc := range []struct {
		name              string
		localWS, remoteWS string
		localAt, remoteAt time.Time
		want              model.StatusName
		tiebreakPick      model.StatusName
	}{
		{"local newer", "wsA", "wsB", t2, t1, "impl", "review"},
		{"remote newer", "wsB", "wsA", t1, t2, "review", "impl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := model.Export{WorkspaceID: tc.localWS, Issues: []model.Issue{ticket("impl")},
				Events: []model.IssueEvent{statusEvent("e-local", "i1", tc.localAt, "open", "impl")}}
			remote := model.Export{WorkspaceID: tc.remoteWS, Issues: []model.Issue{ticket("review")},
				Events: []model.IssueEvent{statusEvent("e-remote", "i1", tc.remoteAt, "open", "review")}}
			if got := mergedStatuses(t, mustThreeWay(t, model.Declared(), base, local, remote))["i1"]; got != tc.want {
				t.Fatalf("merged %q, want %q (the workspace tiebreak alone would pick %q)", got, tc.want, tc.tiebreakPick)
			}
		})
	}
}

// A settle decides no tie: within one category the side whose newest move is
// newer wins, though the other side's history ends in a later settle, the
// carry an apply made at whatever instant it ran.
func TestThreeWayStatusSameCategoryIgnoresASettle(t *testing.T) {
	ticket := func(status model.StatusName) model.Issue {
		return issueWithStatus(t, model.Issue{ID: "i1", IssueType: "task", CreatedAt: t0, UpdatedAt: t0}, status)
	}
	settle := statusEvent("e-local-settle", "i1", t2.Add(time.Hour), "impl", "plan")
	settle.Action = model.ActionSettle
	base := model.Export{Issues: []model.Issue{ticket("open")}}
	local := model.Export{WorkspaceID: "wsB", Issues: []model.Issue{ticket("plan")},
		Events: []model.IssueEvent{statusEvent("e-local", "i1", t1, "open", "impl"), settle}}
	remote := model.Export{WorkspaceID: "wsA", Issues: []model.Issue{ticket("review")},
		Events: []model.IssueEvent{statusEvent("e-remote", "i1", t2, "open", "review")}}
	if got := mergedStatuses(t, mustThreeWay(t, model.Declared(), base, local, remote))["i1"]; got != "review" {
		t.Fatalf("merged %q, want review: the remote move is newer than the local one, and the local settle decides nothing", got)
	}
}

// A side that wrote a status under the config another side's apply renamed
// lands in the new name, and the merge reports the move as a settle so the
// store records it.
func TestThreeWayStatusWrittenUnderARenamedConfigLandsInTheNewName(t *testing.T) {
	c0 := configApply("c0", t0, qaConfig)
	c1 := configApply("c1", t1, reviewConfig, c0)
	base := model.Export{WorkspaceID: "wsA", ConfigApplies: []model.ConfigApply{c0}, Issues: []model.Issue{ticketUnder(t, "i1", "plan", qaConfig)}}
	local := model.Export{WorkspaceID: "wsA", ConfigApplies: []model.ConfigApply{c0, c1}, Issues: []model.Issue{ticketUnder(t, "i1", "plan", reviewConfig)}}
	remote := model.Export{WorkspaceID: "wsB", ConfigApplies: []model.ConfigApply{c0}, Issues: []model.Issue{ticketUnder(t, "i1", "qa", qaConfig)},
		Events: []model.IssueEvent{statusEvent("e-remote", "i1", t2, "plan", "qa")}}

	result := mustThreeWay(t, model.Declared(), base, local, remote)
	merged := provisional(t, result).Issues[0]
	if merged.StatusName() != "review" || merged.Category() != model.CategoryActive {
		t.Fatalf("merged = %q (%s), want review (active)", merged.StatusName(), merged.Category())
	}
	if want := []model.StatusSettle{{IssueID: "i1", From: "qa", To: "review"}}; !reflect.DeepEqual(model.SettleRecords(result.StatusSettles), want) {
		t.Fatalf("StatusSettles = %+v, want %+v", model.SettleRecords(result.StatusSettles), want)
	}
}

// Two applies decided concurrently over one config: A renamed qa to review, B
// added blocked and kept qa. Whichever is in force, a ticket B holds in qa
// lands in that config's name for it: review under A's, qa under B's. Every
// ticket that lands off the status its side stored is reported as a settle.
func TestThreeWayStatusUnderConcurrentAppliesLandsInTheWinnersName(t *testing.T) {
	c0 := configApply("c0", t0, qaConfig)
	for _, tc := range []struct {
		name         string
		renameAt     time.Time
		addAt        time.Time
		wantStatuses map[model.ID]model.StatusName
		wantSettles  []model.StatusSettle
	}{
		{
			name:     "the rename is in force",
			renameAt: t2, addAt: t1,
			wantStatuses: map[model.ID]model.StatusName{"kept": "review", "moved": "review"},
			wantSettles:  []model.StatusSettle{{IssueID: "moved", From: "qa", To: "review"}},
		},
		{
			name:     "the addition is in force",
			renameAt: t1, addAt: t2,
			wantStatuses: map[model.ID]model.StatusName{"kept": "qa", "moved": "qa"},
			wantSettles:  []model.StatusSettle{{IssueID: "kept", From: "review", To: "qa"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			renamed := configApply("c1", tc.renameAt, reviewConfig, c0)
			added := configApply("c2", tc.addAt, blockedConfig, c0)
			// kept was in qa at the base and neither side's work moved it; A's
			// apply settled it to review. B moved moved from plan into qa.
			base := model.Export{WorkspaceID: "wsA", ConfigApplies: []model.ConfigApply{c0}, Issues: []model.Issue{
				ticketUnder(t, "kept", "qa", qaConfig), ticketUnder(t, "moved", "plan", qaConfig),
			}}
			local := model.Export{WorkspaceID: "wsA", ConfigApplies: []model.ConfigApply{c0, renamed}, Issues: []model.Issue{
				ticketUnder(t, "kept", "review", reviewConfig), ticketUnder(t, "moved", "plan", reviewConfig),
			}}
			remote := model.Export{WorkspaceID: "wsB", ConfigApplies: []model.ConfigApply{c0, added}, Issues: []model.Issue{
				ticketUnder(t, "kept", "qa", blockedConfig), ticketUnder(t, "moved", "qa", blockedConfig),
			}, Events: []model.IssueEvent{statusEvent("e-remote", "moved", t2, "plan", "qa")}}

			result := mustThreeWay(t, model.Declared(), base, local, remote)
			if got := mergedStatuses(t, result); !reflect.DeepEqual(got, tc.wantStatuses) {
				t.Fatalf("merged statuses = %v, want %v", got, tc.wantStatuses)
			}
			if !reflect.DeepEqual(model.SettleRecords(result.StatusSettles), tc.wantSettles) {
				t.Fatalf("StatusSettles = %+v, want %+v", model.SettleRecords(result.StatusSettles), tc.wantSettles)
			}
		})
	}
}
