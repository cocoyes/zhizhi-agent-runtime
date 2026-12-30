package search

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/observe"
)

type testProvider func(context.Context, Query) ([]Result, error)

func (f testProvider) Search(ctx context.Context, q Query) ([]Result, error) { return f(ctx, q) }

type testPlan struct {
	model.Model
	text string
}

func (p testPlan) Generate(context.Context, model.ModelInput) (*model.ModelOutput, error) {
	return &model.ModelOutput{Text: p.text}, nil
}
func testEngine(t *testing.T, c Config) *Engine {
	t.Helper()
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestPartialEvidenceBeforeTimeout(t *testing.T) {
	var visible bool
	e := testEngine(t, Config{
		Timeout: 150 * time.Millisecond, MaxEvidenceChars: 3,
		Model: testPlan{text: `{"queries":[{"query":"version","language":"fr"},{"query":"version","language":"en"}]}`},
		Provider: testProvider(func(ctx context.Context, q Query) ([]Result, error) {
			if q.Language == "fr" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return []Result{{URL: "https://docs.example.org", Content: "version"}}, nil
		}),
	})
	r, err := e.Search(t.Context(), Request{Query: "version"}, nil, observe.Func(func(ev observe.Event) {
		if ev.Type == "search.evidence.upserted" {
			visible = true
		}
	}))
	if err != nil || !visible || r.Status != Partial || r.StopReason != "timeout" || r.Stats.Requests != 2 || len(r.Results) != 1 || r.Results[0].Content != "ver" {
		t.Fatalf("partial result: %+v, %v", r, err)
	}
}

func TestSharedRequestsAndPolicy(t *testing.T) {
	var calls atomic.Int32
	var deny atomic.Bool
	e := testEngine(t, Config{
		Mode: Fast, Limits: Limits{Requests: 1, Parallel: 1},
		Policy: func(_ context.Context, p Outbound) (Outbound, error) {
			if deny.Load() {
				return p, errors.New("private details")
			}
			return p, nil
		},
		Provider: testProvider(func(ctx context.Context, q Query) ([]Result, error) {
			calls.Add(1)
			return []Result{{URL: "https://example.org", Content: q.Query}}, nil
		}),
	})
	ctx := e.WithSession(t.Context())
	run := func(ctx context.Context, query string) Report {
		r, err := e.Search(ctx, Request{Query: query}, nil, nil)
		if err != nil {
			t.Error(err)
		}
		return r
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if r := run(ctx, "same"); r.Status != Success {
				t.Errorf("shared: %+v", r)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 || run(ctx, "other").StopReason != "budget_exhausted" {
		t.Fatal("request cap or cache failed")
	}
	deny.Store(true)
	if run(ctx, "same").StopReason != "policy_denied" {
		t.Fatal("cache bypassed policy")
	}
	deny.Store(false)
	if run(t.Context(), "same").Status != Success || calls.Load() != 2 {
		t.Fatal("session leaked")
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if _, err := e.Search(canceled, Request{Query: "same"}, nil, nil); !errors.Is(err, context.Canceled) || calls.Load() != 2 {
		t.Fatalf("cancel: %v", err)
	}
}

func TestQuickStartAndCooldown(t *testing.T) {
	var calls int
	e := testEngine(t, Config{
		Model:      testPlan{text: `{"queries":[]}`},
		QuickStart: func(Request) Action { return ActionSearch },
		Sufficient: func(Request, []Result) bool { return true },
		Provider: testProvider(func(_ context.Context, q Query) ([]Result, error) {
			calls++
			if calls == 1 {
				return []Result{{URL: "https://example.org", Content: "ok"}}, nil
			}
			return nil, &ProviderError{StatusCode: 429, RetryAt: time.Now().Add(time.Minute)}
		}),
	})
	ctx := e.WithSession(t.Context())
	for i, q := range []string{"simple", "limited", "changed"} {
		r, err := e.Search(ctx, Request{Query: q}, nil, nil)
		if err != nil || r.Stats.PlannerCalls != 0 || i == 0 && r.Status != Success || i > 0 && (r.Status != Unavailable || r.StopReason != "rate_limited" || r.RetryAt == "") {
			t.Fatalf("query %q: %+v, %v", q, r, err)
		}
	}
	if calls != 2 {
		t.Fatalf("cooldown: %d requests", calls)
	}
}
