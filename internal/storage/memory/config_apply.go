package memory

import (
	"context"

	"github.com/google/uuid"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// ApplyConfig records the apply storage.ConfigApplyOf decides against the
// config in force this engine holds, stamped with its id and time.
func (e *Engine) ApplyConfig(ctx context.Context, in storage.ApplyConfigInput) (model.ConfigApplied, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	apply, err := storage.ConfigApplyOf(model.InForce(*model.ConfigApplies().In(e.rows)), in)
	if err != nil {
		return model.ConfigApplied{}, err
	}
	apply.ID = model.ID("cfg-" + uuid.NewString())
	apply.CreatedAt = e.clock.Now()
	filed, err := model.ConfigApplies().File(apply)
	if err != nil {
		return model.ConfigApplied{}, err
	}
	model.ConfigApplies().Add(e.rows, filed)
	return model.ConfigApplied{Apply: filed.Row().Clone()}, nil
}

// ConfigInForce is the config this engine's decisions run on now. The engine
// always holds applies: it has no schema below them.
func (e *Engine) ConfigInForce(ctx context.Context) (model.ConfigInForce, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return model.InForce(*model.ConfigApplies().In(e.rows)), nil
}
