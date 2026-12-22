package schedule

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestScheduledLimitAcrossRestart(t *testing.T) {
	ctx := t.Context()
	store := NewMemoryStore()
	results := make(chan Run, 2)
	cfg := Config{
		Store: store,
		Executor: func(_ context.Context, e *Execution) (Result, error) {
			if e.Run.Snapshot.ScheduledRunCount == 0 {
				return Result{}, errors.New("first attempt failed")
			}
			return Result{Output: "done"}, nil
		},
		OnResult: func(r Run) { results <- r },
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.Create(ctx, Context{UserID: "u"}, Definition{Name: "bounded", Instruction: "work", MaxRuns: 2, Schedule: &Rule{Type: "interval", IntervalSeconds: 600}})
	if err != nil {
		t.Fatal(err)
	}
	// Distinct scheduled instants are part of the persisted trigger key.
	// Simulate two restarts without relying on the wall clock advancing.
	first := now().Add(-11 * time.Minute)
	for i, want := range []string{Failed, Succeeded} {
		due := first.Add(time.Duration(i) * 10 * time.Minute)
		task.NextRunAt = &due
		task.Version++
		if err := store.Commit(ctx, task, nil, false); err != nil {
			t.Fatal(err)
		}
		s, err = New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-results:
			if r.Status != want {
				t.Fatalf("got %s, want %s", r.Status, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing scheduled result")
		}
		if err = s.Close(ctx); err != nil {
			t.Fatal(err)
		}
		task, err = s.Get(ctx, "u", task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if want == Failed && (task.Status != Active || task.ScheduledRunCount != 1) {
			t.Fatalf("failed attempt: %+v", task)
		}
	}
	history, err := store.History(ctx, task.ID, 0, 10)
	if err != nil || len(history) != 2 || task.ScheduledRunCount != 2 || task.FailureCount != 1 || task.Status != Completed || task.NextRunAt != nil {
		t.Fatalf("final task: %+v, history=%d err=%v", task, len(history), err)
	}
}

func TestExpiryPreventsLateClaim(t *testing.T) {
	ctx := t.Context()
	s, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	deadline := now().Add(time.Hour)
	task, err := s.Create(ctx, Context{UserID: "u"}, Definition{Name: "expiry", Instruction: "work", MaxRuns: 3, ExpiresAt: &deadline})
	if err != nil {
		t.Fatal(err)
	}
	task, err = s.Update(ctx, "u", task.ID, Definition{Name: "renamed"}, Paused)
	if err != nil || task.MaxRuns != 3 || task.ReadyAt(deadline.Add(-time.Second)) || !task.ReadyAt(deadline) {
		t.Fatalf("deadline boundary: %+v err=%v", task, err)
	}
	past := now().Add(-time.Second)
	task.ExpiresAt = &past
	task.Version++
	if err = s.Store().Commit(ctx, task, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.claim(ctx, task, false, nil); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("late claim: %v", err)
	}
	task, err = s.Get(ctx, "u", task.ID)
	if err != nil || task.Status != Completed || task.NextRunAt != nil || task.RunCount != 0 {
		t.Fatalf("past deadline: %+v err=%v", task, err)
	}
}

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
