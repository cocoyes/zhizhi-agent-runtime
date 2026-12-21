package schedule

import (
	"context"
	"testing"
	"time"
)

func TestSuspensionKeepsStagedMemoryPrivate(t *testing.T) {
	ctx := context.Background()
	results := make(chan Run, 2)
	s, err := New(Config{OnResult: func(r Run) { results <- r }, Executor: func(ctx context.Context, e *Execution) (Result, error) {
		if e.Decision == nil {
			if err := e.Set("cursor", "next"); err != nil {
				return Result{}, err
			}
			return Result{Checkpoint: "approval"}, nil
		}
		if e.Memory()["cursor"] != "next" {
			t.Error("lost pending state")
		}
		return Result{Output: "done"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	task, err := s.Create(ctx, Context{UserID: "u", Metadata: map[string]any{"api_key": "hidden"}}, Definition{Name: "test", Instruction: "work"})
	if err != nil {
		t.Fatal(err)
	}
	take := func() Run {
		select {
		case r := <-results:
			return r
		case <-time.After(3 * time.Second):
			t.Fatal("timeout")
			return Run{}
		}
	}
	r, err := s.RunNow(ctx, "u", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if take().Status != Suspended {
		t.Fatal("not suspended")
	}
	before, _ := s.Get(ctx, "u", task.ID)
	if before.Memory != nil || before.Metadata["api_key"] == "hidden" {
		t.Fatal("unexpected state")
	}
	if _, err = s.Decide(ctx, "u", r.ID, true); err != nil {
		t.Fatal(err)
	}
	final := take()
	after, _ := s.Get(ctx, "u", task.ID)
	if final.Status != Succeeded || final.EventCount != 4 || after.Memory["cursor"] != "next" || after.ActiveRun != "" {
		t.Fatalf("bad final run: %+v", final)
	}
}
