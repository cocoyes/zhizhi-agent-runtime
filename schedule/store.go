package schedule

import (
	"context"
	"time"
)

// Store owns task definitions and run history. Implementations must be safe
// for concurrent use, return detached snapshots and not retain mutable inputs.
// Missing Task and Run lookups return ErrNotFound. The host owns the store's
// lifecycle, schema, retention and access policies.
type Store interface {
	// Commit atomically saves next and optionally its run. Version 1 inserts
	// a new task. Otherwise the persisted version must equal next.Version-1.
	// If run != nil, insertRun creates a unique run ID and (TaskID, TriggerKey);
	// false updates that same run without changing its task or trigger.
	// A version or uniqueness conflict must leave both records unchanged
	// and return an error matching ErrConflict.
	Commit(ctx context.Context, next Task, run *Run, insertRun bool) error

	Task(ctx context.Context, id string) (Task, error)
	// List matches the exact user ID and uses stable pagination.
	List(ctx context.Context, user string, offset, limit int) ([]Task, error)
	// Ready returns at most limit tasks eligible at now. This is a read only:
	// competing schedulers claim a task by calling Commit with its next version.
	Ready(ctx context.Context, now time.Time, limit int) ([]Task, error)
	Run(ctx context.Context, id string) (Run, error)
	// History returns a single task's runs, most recent start first.
	History(ctx context.Context, taskID string, offset, limit int) ([]Run, error)
}

// LimitReached reports whether new runs are barred. The deadline is exclusive.
func (t Task) LimitReached(at time.Time) bool {
	return (t.MaxRuns > 0 && t.ScheduledRunCount >= t.MaxRuns) ||
		(t.ExpiresAt != nil && !at.Before(*t.ExpiresAt))
}

// ReadyAt includes idle tasks due for completion, even while paused.
// Expired leases require recovery even on a paused or cancelled task.
func (t Task) ReadyAt(now time.Time) bool {
	if t.LeaseUntil != nil && !t.LeaseUntil.After(now) {
		return true
	}
	if t.ActiveRun != "" || (t.Status != Active && t.Status != Paused) {
		return false
	}
	return t.LimitReached(now) || (t.Status == Active && t.NextRunAt != nil && !t.NextRunAt.After(now))
}

// EventStore is independent of the task transaction. Implementations must
// be concurrency safe and return detached snapshots.
type EventStore interface {
	// Append accepts positive, increasing sequence numbers per run. A resumed
	// run may start above one if earlier events are unavailable. Reject repeats
	// and out-of-order writes with ErrConflict.
	Append(ctx context.Context, event Event) error
	// Events reads up to limit entries in ascending sequence order, after
	// the exclusive cursor. Use zero to start at the first retained event.
	Events(ctx context.Context, runID string, after int64, limit int) ([]Event, error)
}
