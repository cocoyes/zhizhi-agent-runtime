package zhizhi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/tool"
)

func domainResult(args string) *model.ModelOutput {
	call := model.ToolCallRequest{ID: "choice", Type: "function"}
	call.Function.Name = domainToolName
	call.Function.Arguments = args
	return &model.ModelOutput{ToolCalls: []model.ToolCallRequest{call}, Usage: model.Usage{TotalTokens: 7}}
}

func TestDomainSelectionComplex(t *testing.T) {
	prompts := map[string]string{"Returns": "#returns-policy", "Billing": "#billing-policy"}
	base := &recoveryModel{}
	selections := 0
	m := instructionTestModel{base, func(in model.ModelInput) (*model.ModelOutput, error) {
		raw, _ := json.Marshal(in)
		if len(in.Tools) == 1 && in.Tools[0].Function.Name == domainToolName {
			selections++
			if in.ToolChoice != model.ToolChoiceForced || len(in.Messages) != 2 || in.Messages[1].Content != "refund" ||
				!strings.Contains(string(in.Tools[0].Function.Parameters), `"enum":["","Billing","Returns"]`) || strings.Contains(string(raw), "#") {
				t.Errorf("unexpected selection input %s", raw)
			}
			return domainResult(`{"domain":"Returns"}`), nil
		}
		if strings.Count(string(raw), "#returns-policy") != 1 || strings.Contains(string(raw), "#billing-policy") || in.Messages[0].Role != model.RoleSystem || !strings.Contains(in.Messages[0].Content, "#returns-policy") {
			t.Errorf("unexpected domain in call %d", base.calls)
		}
		return base.Generate(t.Context(), in)
	}}
	lookup := tool.Func("lookup", "lookup", func(context.Context, struct{}) (string, error) { return "ok", nil })
	a, err := New(WithModel(m), WithDomainInstructions(prompts), WithTools(lookup), WithPlannerRecovery(PlannerRecoveryPolicy{InitialFallback: InitialFallbackBoundedAgentic, MaxFallbackTools: 1}))
	if err != nil {
		t.Fatal(err)
	}
	clear(prompts)
	mode := RunModeAgentComplex
	resp, err := a.Run(t.Context(), Request{Input: "refund", Mode: &mode}, WithRunDomainSelection(true), WithRunInstructions(RunInstruction{Text: "#other"}))
	if err != nil || selections != 1 || base.calls != 5 || resp.Stats.ModelCalls != 6 || resp.ToolCalls != 1 {
		t.Fatalf("selections=%d calls=%d resp=%+v err=%v", selections, base.calls, resp, err)
	}
}

func TestDomainSelectionFallback(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		limit      int
		disabled   bool
	}{
		{name: "empty", args: `{"domain":""}`},
		{name: "unknown", args: `{"domain":"unregistered"}`},
		{name: "ambiguous", args: `{"domain":"","domain":"A"}`},
		{name: "malformed", args: "{"},
		{name: "extra", args: `{"domain":"A","text":"unexpected"}`},
		{name: "provider error"},
		{name: "timeout"},
		{name: "panic"},
		{name: "disabled", disabled: true},
		{name: "budget", limit: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			m := instructionTestModel{&complexModel{}, func(in model.ModelInput) (*model.ModelOutput, error) {
				calls++
				if len(in.Tools) > 0 {
					switch tc.name {
					case "provider error":
						return nil, errors.New("selection unavailable")
					case "timeout":
						return nil, context.DeadlineExceeded
					case "panic":
						panic("selector failure")
					}
					return domainResult(tc.args), nil
				}
				if len(in.Messages) != 2 || in.Messages[0].Content != "base" || in.Messages[1].Content != "question" {
					t.Errorf("changed input: %v", in.Messages)
				}
				return &model.ModelOutput{Text: "ok"}, nil
			}}
			a, err := New(WithModel(m), WithSystemPrompt("base"), WithDomainInstructions(map[string]string{"A": "secret"}), WithBudget(Budget{MaxModelCalls: tc.limit}))
			if err != nil {
				t.Fatal(err)
			}
			var options []RunOption
			if !tc.disabled {
				options = append(options, WithRunDomainSelection(true))
			}
			resp, err := a.Run(t.Context(), Request{Input: "question"}, options...)
			want := 2
			if tc.disabled || tc.limit == 1 {
				want = 1
			}
			if err != nil || calls != want || resp.Text != "ok" {
				t.Fatalf("calls=%d resp=%+v err=%v", calls, resp, err)
			}
		})
	}
}

type domainStreamModel struct{ streamModel }

func (*domainStreamModel) Generate(context.Context, model.ModelInput) (*model.ModelOutput, error) {
	return domainResult(`{"domain":"Billing"}`), nil
}
func (*domainStreamModel) Stream(_ context.Context, in model.ModelInput) (model.Stream, error) {
	if len(in.Tools) != 0 || !strings.Contains(in.Messages[0].Content, "#billing-policy") {
		return nil, errors.New("missing policy or selector tool leaked")
	}
	return &finalTextStream{}, nil
}

func TestDomainSelectionStream(t *testing.T) {
	a, err := New(WithModel(&domainStreamModel{}), WithDomainInstructions(map[string]string{"Billing": "#billing-policy"}))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := a.Stream(t.Context(), Request{Input: "invoice"}, WithRunDomainSelection(true))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for {
		event, err := stream.Recv(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if resp := event.Response; resp != nil {
			if resp.Usage.TotalTokens != 7 || resp.Stats.ModelCalls != 2 || resp.ToolCalls != 0 {
				t.Fatalf("response=%+v", resp)
			}
			break
		}
	}
}
