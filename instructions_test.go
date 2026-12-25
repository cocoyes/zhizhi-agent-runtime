package zhizhi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cocoyes/zhizhi-agent-runtime/middleware"
	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/plan"
	"github.com/cocoyes/zhizhi-agent-runtime/tool"
)

type instructionTestModel struct {
	model.Model
	generate func(model.ModelInput) (*model.ModelOutput, error)
}

func (m instructionTestModel) Generate(_ context.Context, in model.ModelInput) (*model.ModelOutput, error) {
	return m.generate(in)
}

func checkInstructions(t *testing.T, in model.ModelInput, stage InstructionStage) {
	t.Helper()
	var all string
	for _, msg := range in.Messages {
		all += msg.Content
		if strings.Contains(msg.Content, "#shared") && msg.Role != model.RoleUser {
			t.Error("user preference promoted")
		}
		if strings.Contains(msg.Content, "#stage-") && msg.Role != model.RoleSystem {
			t.Error("lost developer role")
		}
	}
	if strings.Count(all, "#shared") != 1 || strings.Count(all, "#stage-") != 1 || !strings.Contains(all, "#stage-"+string(stage)) {
		t.Errorf("unexpected instructions for %s: %.300s", stage, all)
	}
}

func stagedInstructions() []RunInstruction {
	values := []RunInstruction{{Text: "#shared"}}
	for _, s := range []InstructionStage{InstructionPlanner, InstructionExecutor, InstructionRecovery, InstructionReplan, InstructionFinal} {
		values = append(values, RunInstruction{Stage: s, Text: "#stage-" + string(s), Trusted: true})
	}
	return values
}

func TestRunInstructionsSimple(t *testing.T) {
	base := &scriptedModel{}
	history := []model.Message{model.UserMessage(model.TextPart("prior"))}
	loads := 0
	p := &RunInstructionProvider{Load: func(ctx context.Context, c InstructionContext) ([]RunInstruction, error) {
		loads++
		if c.Input != "now" || c.UserID != "u" || c.SessionID != "s" || c.Messages[0].Parts[0].Text != "prior" {
			t.Fatal(c)
		}
		c.Messages[0].Parts[0].Text = "modified"
		return stagedInstructions(), nil
	}}
	m := instructionTestModel{base, func(in model.ModelInput) (*model.ModelOutput, error) {
		if base.calls < 2 {
			checkInstructions(t, in, InstructionExecutor)
		} else if len(in.Messages) != 3 || in.Messages[0].Content != "base" {
			t.Fatal(in.Messages)
		}
		return base.Generate(t.Context(), in)
	}}
	lookup := tool.Func("weather.get", "weather", func(context.Context, struct {
		City string `json:"city"`
	}) (string, error) {
		return "ok", nil
	})
	a, err := New(WithModel(m), WithSystemPrompt("base"), WithTools(lookup))
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Input: "now", UserID: "u", SessionID: "s", Messages: history}
	_, err = a.Run(t.Context(), req, WithRunInstructionProvider(p), WithRunInstructionProvider(p), WithRunInstructions(RunInstruction{Text: " #shared ", Trusted: true, Stage: InstructionExecutor}))
	if err != nil || loads != 1 || base.calls != 2 || history[0].Parts[0].Text != "prior" {
		t.Fatalf("err=%v loads=%d calls=%d", err, loads, base.calls)
	}
	if _, err = a.Run(t.Context(), req); err != nil {
		t.Fatal(err)
	}
}

func TestRunInstructionsRecovery(t *testing.T) {
	base := &recoveryModel{}
	stages := []InstructionStage{InstructionPlanner, InstructionPlanner, InstructionRecovery, InstructionRecovery, InstructionFinal}
	m := instructionTestModel{base, func(in model.ModelInput) (*model.ModelOutput, error) {
		checkInstructions(t, in, stages[base.calls])
		return base.Generate(t.Context(), in)
	}}
	lookup := tool.Func("lookup", "lookup", func(context.Context, struct{}) (string, error) { return "ok", nil })
	a, err := New(WithModel(m), WithTools(lookup), WithPlannerRecovery(PlannerRecoveryPolicy{InitialFallback: InitialFallbackBoundedAgentic, MaxFallbackTools: 1}))
	if err != nil {
		t.Fatal(err)
	}
	loads := 0
	p := &RunInstructionProvider{Load: func(context.Context, InstructionContext) ([]RunInstruction, error) {
		loads++
		return stagedInstructions(), nil
	}}
	mode := RunModeAgentComplex
	resp, err := a.Run(t.Context(), Request{Input: "lookup", Mode: &mode}, WithRunInstructionProvider(p))
	if err != nil || loads != 1 || base.calls != 5 || resp.ToolCalls != 1 {
		t.Fatalf("err=%v loads=%d calls=%d response=%+v", err, loads, base.calls, resp)
	}
}

func TestRunInstructionsReplan(t *testing.T) {
	calls := 0
	m := instructionTestModel{&complexModel{}, func(in model.ModelInput) (*model.ModelOutput, error) {
		calls++
		switch calls {
		case 1:
			checkInstructions(t, in, InstructionPlanner)
			return &model.ModelOutput{Text: `{"version":1,"steps":[{"id":"read","mode":"tool","capability":"lookup"}]}`}, nil
		case 2:
			checkInstructions(t, in, InstructionReplan)
			return &model.ModelOutput{Text: `{"remove_steps":["read"]}`}, nil
		default:
			checkInstructions(t, in, InstructionFinal)
			return &model.ModelOutput{Text: "ok"}, nil
		}
	}}
	lookup := tool.Func("lookup", "lookup", func(context.Context, struct{}) (string, error) { return "", errors.New("failed") })
	a, err := New(WithModel(m), WithTools(lookup), WithPlannerRecovery(PlannerRecoveryPolicy{DisableOutputTool: true}))
	if err != nil {
		t.Fatal(err)
	}
	mode := RunModeAgentComplex
	loads := 0
	p := &RunInstructionProvider{Load: func(context.Context, InstructionContext) ([]RunInstruction, error) {
		loads++
		return stagedInstructions(), nil
	}}
	resp, err := a.Run(t.Context(), Request{Input: "lookup", Mode: &mode}, WithRunInstructionProvider(p))
	if err != nil || loads != 1 || calls != 3 || resp.Replans != 1 {
		t.Fatalf("err=%v loads=%d calls=%d response=%+v", err, loads, calls, resp)
	}
}

func TestRunInstructionsConcurrent(t *testing.T) {
	var loads, calls atomic.Int32
	p := &RunInstructionProvider{Load: func(_ context.Context, c InstructionContext) ([]RunInstruction, error) {
		loads.Add(1)
		return []RunInstruction{{Text: "pref-" + c.UserID}}, nil
	}}
	m := instructionTestModel{&complexModel{}, func(in model.ModelInput) (*model.ModelOutput, error) {
		calls.Add(1)
		if len(in.Messages) < 4 || !strings.HasSuffix(in.Messages[0].Content, "pref-"+in.Messages[1].Content) {
			t.Errorf("cross-run messages: %v", in.Messages)
		}
		return &model.ModelOutput{Text: "ok"}, nil
	}}
	planner := plannerFunc(func(context.Context, string, []model.ToolSpec) (plan.Plan, error) {
		step := plan.Step{ID: "a", Mode: plan.StepModeAgentic, Goal: "read", SuccessCriteria: "done", Capabilities: []string{"lookup"}, ToolBudget: plan.ToolCallBudget{Max: 1}}
		other := step
		other.ID = "b"
		other.Input = map[string]any{"query": "b"}
		return plan.Plan{Version: 1, Steps: []plan.Step{step, other}}, nil
	})
	lookup := tool.Func("lookup", "lookup", func(context.Context, struct{}) (string, error) { return "ok", nil })
	a, err := New(WithModel(m), WithPlanner(planner), WithTools(lookup), WithBudget(Budget{MaxParallelSteps: 2, MaxModelCalls: 3}))
	if err != nil {
		t.Fatal(err)
	}
	mode := RunModeAgentComplex
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			id := fmt.Sprint(i)
			resp, err := a.Run(t.Context(), Request{Mode: &mode, UserID: id, Input: id}, WithRunInstructionProvider(p))
			if err != nil || resp.Batches != 1 || resp.PlanSteps != 2 {
				t.Errorf("%+v %v", resp, err)
			}
		})
	}
	wg.Wait()
	if loads.Load() != 4 || calls.Load() != 12 {
		t.Fatalf("loads=%d calls=%d", loads.Load(), calls.Load())
	}
}

func TestRunInstructionsFailure(t *testing.T) {
	m := &complexModel{}
	a, err := New(WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	fail := errors.New("unavailable")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &RunInstructionProvider{Load: func(context.Context, InstructionContext) ([]RunInstruction, error) { return nil, fail }}
	option := WithRunInstructionProvider(p)
	if _, err = a.Run(ctx, Request{}, option); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	p.Optional = true
	if _, err = a.Run(ctx, Request{}, option); err != nil {
		t.Fatal(err)
	}
	p.Load = func(context.Context, InstructionContext) ([]RunInstruction, error) { cancel(); return nil, fail }
	if _, err = a.Run(ctx, Request{}, option); !errors.Is(err, context.Canceled) || m.calls != 1 {
		t.Fatalf("err=%v calls=%d", err, m.calls)
	}
}

func TestRunInstructionsResume(t *testing.T) {
	loads, calls := 0, 0
	hints := stagedInstructions()
	p := &RunInstructionProvider{Load: func(context.Context, InstructionContext) ([]RunInstruction, error) { loads++; return hints, nil }}
	m := instructionTestModel{&complexModel{}, func(in model.ModelInput) (*model.ModelOutput, error) {
		calls++
		checkInstructions(t, in, InstructionFinal)
		return &model.ModelOutput{Text: "sent"}, nil
	}}
	write := tool.Func("send", "send", func(context.Context, struct {
		Text string `json:"text"`
	}) (string, error) {
		return "sent", nil
	}, tool.WithCapabilities("message.send"), tool.WithSideEffect(tool.SideEffectWrite), tool.WithIdempotency(tool.IdempotencyIdempotent), tool.WithConfirmation(tool.ConfirmationAlways))
	a, err := New(WithModel(m), WithTools(write), WithPlanner(writePlanner{}))
	if err != nil {
		t.Fatal(err)
	}
	mode := RunModeAgentComplex
	resp, err := a.Run(t.Context(), Request{Mode: &mode, Input: "send"}, WithRunInstructionProvider(p))
	if err != nil || !resp.Suspended {
		t.Fatalf("%+v %v", resp, err)
	}
	hints[0].Text = "changed"
	_, err = a.Resume(t.Context(), ResumeRequest{RunID: resp.RunID, Checkpoint: resp.Checkpoint, Decision: true}, WithRunInstructionProvider(p))
	if err != nil || loads != 1 || calls != 1 {
		t.Fatalf("err=%v loads=%d calls=%d", err, loads, calls)
	}
}

func TestRunInstructionsStreamRetry(t *testing.T) {
	loads, attempts := 0, 0
	p := &RunInstructionProvider{Load: func(context.Context, InstructionContext) ([]RunInstruction, error) {
		loads++
		return stagedInstructions(), nil
	}}
	retry := func(next middleware.ModelStreamHandler) middleware.ModelStreamHandler {
		return func(ctx context.Context, in model.ModelInput) (model.Stream, error) {
			stream, err := next(ctx, in)
			if err != nil {
				return next(ctx, in)
			}
			return stream, nil
		}
	}
	inspect := func(next middleware.ModelStreamHandler) middleware.ModelStreamHandler {
		return func(ctx context.Context, in model.ModelInput) (model.Stream, error) {
			checkInstructions(t, in, InstructionExecutor)
			attempts++
			if attempts == 1 {
				return nil, errors.New("temporary")
			}
			return next(ctx, in)
		}
	}
	lookup := tool.Func("weather.get", "weather", func(context.Context, struct {
		City string `json:"city"`
	}) (string, error) {
		return "ok", nil
	})
	a, err := New(WithModel(&streamModel{}), WithTools(lookup))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := a.Stream(t.Context(), Request{Input: "weather"}, WithRunInstructionProvider(p), WithRunModelStreamMiddleware(retry, inspect))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for {
		event, err := stream.Recv(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if event.Response != nil {
			break
		}
	}
	if loads != 1 || attempts != 3 {
		t.Fatalf("loads=%d attempts=%d", loads, attempts)
	}
}
