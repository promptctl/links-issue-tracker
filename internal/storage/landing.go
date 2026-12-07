package storage

import "github.com/promptctl/links-issue-tracker/internal/model"

// Landing is what a write that lands an export whole — a sync, a restore — had
// to change on the way in so the store's rules hold over what it landed: the
// parent edges it cut because they closed a loop, the tickets it moved into an
// epic, the tickets it gave a rank key of their own, and the tickets it carried
// onto the statuses the landed config puts in force. All are empty when the
// export already kept the rules.
type Landing struct {
	Unlooped []Unlooped           `json:"unlooped,omitempty"`
	Rehomed  []Rehomed            `json:"rehomed,omitempty"`
	Rekeyed  []Rekeyed            `json:"rekeyed,omitempty"`
	Settled  []model.StatusSettle `json:"settled,omitempty"`
}

// Replacement is what a restore's replace did: the tickets it removed, what
// landing the export under the store's rules changed, and the record
// collections it left as the store held them because the export predates them.
// All are read inside the replace's own transaction, so they describe the rows
// it cleared, not a read taken before it.
type Replacement struct {
	Removed []Removed
	Landing Landing
	Kept    []model.Collection
}

// Removed is a ticket the store held that the export, as it landed, does not.
// A ticket is its id and its birth (created_at), so one the export holds under
// the same id but born at another instant is removed too.
type Removed struct {
	IssueID model.ID   `json:"issue_id"`
	Title   model.Text `json:"title"`
}

// Rekeyed is one ticket a landing gave a new rank key so that no two tickets
// share one: the key it held, and the key it holds now. Its place in every
// listing is unchanged: only the tie that the id used to break is gone.
type Rekeyed struct {
	IssueID model.ID `json:"issue_id"`
	From    string   `json:"from"`
	Rank    string   `json:"rank"`
}
