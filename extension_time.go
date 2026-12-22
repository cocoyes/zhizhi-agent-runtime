package zhizhi

import (
	"context"
	"time"

	"github.com/cocoyes/zhizhi-agent-runtime/internal/prompttime"
	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/schedule"
	"github.com/cocoyes/zhizhi-agent-runtime/tool"
)

// Decorate the model for this run only. The clock stays out of caller-owned
// history and checkpoints, so a resumed run gets a fresh reference.
type timedModel struct {
	model.Model
	now time.Time
}

func (r *runtime) withExtensionTime(ctx context.Context, req Request, base model.Model, registry *tool.Registry) model.Model {
	if r.cfg.web == nil && r.cfg.scheduler == nil {
		return base
	}
	_, searchable := registry.Get("smart_search")
	e, background := ctx.Value(executionKey{}).(*schedule.Execution)
	if !background && !(r.cfg.web != nil && searchable) && !hasTaskTool(registry, r.cfg.management) {
		return base
	}

	fallback := "UTC"
	if r.cfg.scheduler != nil {
		fallback = r.cfg.scheduler.Timezone()
	}
	zone, _ := req.Metadata["timezone"].(string)
	if background {
		zone = e.Run.Snapshot.Schedule.Timezone
	}
	return &timedModel{Model: base, now: prompttime.At(time.Now(), zone, fallback)}
}

func hasTaskTool(registry *tool.Registry, ids map[string]bool) bool {
	for id := range ids {
		if _, ok := registry.Get(id); ok {
			return true
		}
	}
	return false
}

func (m *timedModel) input(in model.ModelInput) model.ModelInput {
	msgs := in.Messages
	if len(msgs) > 0 && msgs[0].Role == model.RoleSystem && len(msgs[0].Parts) == 0 {
		in.Messages = append([]model.Message(nil), msgs...)
		in.Messages[0].Content += "\n\n" + prompttime.Format(m.now)
	} else {
		in.Messages = append([]model.Message{model.SystemMessage(prompttime.Format(m.now))}, msgs...)
	}
	return in
}

func (m *timedModel) Generate(ctx context.Context, in model.ModelInput) (*model.ModelOutput, error) {
	return m.Model.Generate(ctx, m.input(in))
}

func (m *timedModel) Stream(ctx context.Context, in model.ModelInput) (model.Stream, error) {
	return m.Model.Stream(ctx, m.input(in))
}
