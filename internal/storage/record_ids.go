package storage

import (
	"github.com/google/uuid"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// The ids an engine mints for the rows it records, one prefix per kind of
// row. [LAW:single-enforcer] every engine mints through these, so the store
// and the memory engine cannot mint two shapes of one kind's id.
func NewCommentID() model.ID     { return newRecordID("cmt-") }
func NewEventID() model.ID       { return newRecordID("evt-") }
func NewPlanReviewID() model.ID  { return newRecordID("rvw-") }
func NewConfigApplyID() model.ID { return newRecordID("cfg-") }

func newRecordID(prefix string) model.ID { return model.ID(prefix + uuid.NewString()) }
