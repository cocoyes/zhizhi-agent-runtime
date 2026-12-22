// Package storetest provides reusable contract checks for host implementations.
// Use an isolated empty store. The checks write records and do not remove them.
package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/cocoyes/zhizhi-agent-runtime/schedule"
)

// Run checks the core store independently of event persistence.
func Run(t *testing.T, newStore func() schedule.Store) {
	t.Helper()
	s := newStore()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	task := schedule.Task{
		ID: "task-1", Context: schedule.Context{UserID: "Alice", Metadata: map[string]any{"city": "Oslo"}},
		Name: "news", Instruction: "Fetch news", Schedule: schedule.Rule{Type: "daily", Time: "09:00", Timezone: "UTC"},
		Version: 1, Status: schedule.Active, NextRunAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Commit(ctx, task, nil, false); err != nil {
		t.Fatal(err)
	}
	task.Metadata["city"] = "changed"
	ready, err := s.Ready(ctx, now, 1)
	if err != nil || len(ready) != 1 || ready[0].ID != task.ID || ready[0].Metadata["city"] != "Oslo" {
		t.Fatalf("due task snapshot: %v, %v", ready, err)
	}
	if list, err := s.List(ctx, "alice", 0, 10); err != nil || len(list) != 0 {
		t.Fatalf("user isolation: %v, %v", list, err)
	}
	if _, err := s.Run(ctx, "missing"); !errors.Is(err, schedule.ErrNotFound) {
		t.Fatalf("missing run: %v", err)
	}

	// Both schedulers read the same version. Even with different trigger keys
	// only one may commit its run and lease.
	lease := now.Add(time.Minute)
	results := make(chan error, 2)
	for _, id := range []string{"run-a", "run-b"} {
		go func() {
			next := ready[0]
			next.Version++
			next.ActiveRun = id
			next.LeaseUntil = &lease
			r := schedule.Run{ID: id, TaskID: task.ID, Snapshot: ready[0], TriggerKey: id, StartedAt: now, ScheduledAt: now, Status: schedule.Running}
			results <- s.Commit(ctx, next, &r, true)
		}()
	}
	a, b := <-results, <-results
	if a == nil {
		a, b = b, a
	}
	if b != nil || !errors.Is(a, schedule.ErrConflict) {
		t.Fatalf("competing claims: %v, %v", a, b)
	}
	if due, err := s.Ready(ctx, now, 1); err != nil || len(due) != 0 {
		t.Fatalf("active lease returned: %v, %v", due, err)
	}
	expired, err := s.Ready(ctx, lease, 1)
	if err != nil || len(expired) != 1 {
		t.Fatalf("expired lease: %v, %v", expired, err)
	}
	history, err := s.History(ctx, task.ID, 0, 10)
	if err != nil || len(history) != 1 || expired[0].ActiveRun != history[0].ID {
		t.Fatalf("claim history: %v, %v", history, err)
	}
	next := expired[0]
	next.Version++
	next.ActiveRun = ""
	next.LeaseUntil = nil
	next.Status = schedule.Paused
	next.MaxRuns = 3
	next.ScheduledRunCount = 1
	next.ExpiresAt = &lease
	duplicate := history[0]
	duplicate.ID = "duplicate"
	if err := s.Commit(ctx, next, &duplicate, true); !errors.Is(err, schedule.ErrConflict) {
		t.Fatalf("duplicate trigger: %v", err)
	}
	history[0].Status = schedule.Interrupted
	history[0].FinishedAt = &lease
	if err := s.Commit(ctx, next, &history[0], false); err != nil {
		t.Fatalf("atomic update after conflict: %v", err)
	}
	saved, err := s.Task(ctx, task.ID)
	if err != nil || saved.ActiveRun != "" || saved.Status != schedule.Paused {
		t.Fatalf("final task: %v, %v", saved, err)
	}
	if saved.MaxRuns != 3 || saved.ScheduledRunCount != 1 || saved.ExpiresAt == nil || !saved.ExpiresAt.Equal(lease) {
		t.Fatal("task limits missing from saved state")
	}
	if due, err := s.Ready(ctx, lease, 1); err != nil || len(due) != 1 || due[0].ID != task.ID {
		t.Fatalf("expired paused task: %v, %v", due, err)
	}
	run, err := s.Run(ctx, history[0].ID)
	if err != nil || run.Status != schedule.Interrupted {
		t.Fatalf("final run: %v, %v", run, err)
	}
}

// RunEvents checks an independent event store, including a resumed run.
func RunEvents(t *testing.T, newStore func() schedule.EventStore) {
	t.Helper()
	s := newStore()
	ctx := t.Context()
	e := schedule.Event{RunID: "resumed", Type: "task.started", Sequence: 4, CreatedAt: time.Now().UTC()}
	if err := s.Append(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, e); !errors.Is(err, schedule.ErrConflict) {
		t.Fatalf("duplicate sequence: %v", err)
	}
	e.Sequence++
	if err := s.Append(ctx, e); err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(ctx, e.RunID, 4, 1)
	if err != nil || len(events) != 1 || events[0].Sequence != 5 {
		t.Fatalf("exclusive cursor: %v, %v", events, err)
	}
}
