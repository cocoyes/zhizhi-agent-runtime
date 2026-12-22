// Package schedule runs user-owned recurring tasks with a pluggable executor and store.
package schedule

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

var (
	ErrConflict     = errors.New("schedule: stale task version")
	ErrNotFound     = errors.New("schedule: not found")
	ErrLimitReached = errors.New("schedule: run limit or expiration reached")
)

const (
	Active      = "active"
	Paused      = "paused"
	Cancelled   = "cancelled"
	Completed   = "completed"
	Running     = "running"
	Suspended   = "suspended"
	Succeeded   = "succeeded"
	Failed      = "failed"
	Interrupted = "interrupted"
)

type Rule struct {
	Type            string `json:"type" jsonschema:"enum=once,enum=interval,enum=daily,enum=weekly,enum=cron"`
	IntervalSeconds int64  `json:"interval_seconds,omitempty"`
	Time            string `json:"time,omitempty"`
	Weekdays        []int  `json:"weekdays,omitempty"`
	At              string `json:"at,omitempty"`
	Expression      string `json:"expression,omitempty"`
	Timezone        string `json:"timezone,omitempty"`
}

// Next returns the first occurrence strictly after base. Wall clock rules
// follow local calendar time, intervals measure elapsed time.
func (r Rule) Next(base time.Time) (time.Time, error) {
	loc, err := time.LoadLocation(r.Timezone)
	if err != nil {
		return time.Time{}, err
	}
	invalid := errors.New("schedule: invalid or expired rule")
	switch r.Type {
	case "once":
		if r.At == "" && r.IntervalSeconds > 0 {
			return (Rule{Type: "interval", IntervalSeconds: r.IntervalSeconds}).Next(base)
		}
		if r.At == "today" || r.At == "tomorrow" {
			day := base.In(loc)
			if r.At == "tomorrow" {
				day = day.AddDate(0, 0, 1)
			}
			r.At = day.Format("2006-01-02") + "T" + r.Time
		}
		at, err := time.Parse(time.RFC3339, r.At)
		if err != nil {
			at, err = time.ParseInLocation("2006-01-02T15:04", r.At, loc)
		}
		if err != nil || !at.After(base) {
			return time.Time{}, invalid
		}
		return at.UTC(), nil
	case "interval":
		if r.IntervalSeconds <= 0 || r.IntervalSeconds > int64((1<<63-1)/time.Second) {
			return time.Time{}, invalid
		}
		return base.Add(time.Duration(r.IntervalSeconds) * time.Second).UTC(), nil
	case "daily", "weekly":
		clock, err := time.Parse("15:04", r.Time)
		if err != nil {
			return time.Time{}, err
		}
		days := "*"
		if r.Type == "weekly" {
			if len(r.Weekdays) == 0 {
				return time.Time{}, invalid
			}
			var parts []string
			for _, day := range r.Weekdays {
				if day < 0 || day > 6 {
					return time.Time{}, invalid
				}
				parts = append(parts, strconv.Itoa(day))
			}
			days = strings.Join(parts, ",")
		}
		r.Expression = fmt.Sprintf("%d %d * * %s", clock.Minute(), clock.Hour(), days)
	case "cron":
		if len(strings.Fields(r.Expression)) != 5 {
			return time.Time{}, invalid
		}
	default:
		return time.Time{}, invalid
	}
	expr, err := cron.ParseStandard(r.Expression)
	if err != nil {
		return time.Time{}, err
	}
	next := expr.Next(base.In(loc))
	if next.IsZero() {
		return time.Time{}, invalid
	}
	return next.UTC(), nil
}

type Context struct {
	UserID    string         `json:"user_id"`
	SessionID string         `json:"session_id"`
	Input     string         `json:"input"`
	Metadata  map[string]any `json:"metadata"`
}

type Task struct {
	ID string `json:"id"`
	Context
	Name          string         `json:"name"`
	Instruction   string         `json:"instruction"`
	Schedule      Rule           `json:"schedule"`
	Memory        map[string]any `json:"memory"`
	Status        string         `json:"status"`
	NextRunAt     *time.Time     `json:"next_run_at"`
	LastRunAt     *time.Time     `json:"last_run_at"`
	LastSuccessAt *time.Time     `json:"last_success_at"`
	RunCount      int64          `json:"run_count"`
	// ScheduledRunCount excludes manual runs and counts an automatic run
	// exactly once, when the claim commits, regardless of its outcome.
	ScheduledRunCount int64      `json:"scheduled_run_count"`
	MaxRuns           int64      `json:"max_runs,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	FailureCount      int64      `json:"failure_count"`
	Version           int64      `json:"version"`
	ActiveRun         string     `json:"active_run"`
	LeaseUntil        *time.Time `json:"lease_until"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

type Result struct {
	AgentRunID string         `json:"agent_run_id"`
	Output     string         `json:"output"`
	Checkpoint string         `json:"checkpoint"`
	Details    map[string]any `json:"details"`
}

type Run struct {
	EventCount    int64          `json:"event_count"`
	PendingMemory map[string]any `json:"pending_memory,omitempty"`
	ID            string         `json:"id"`
	TaskID        string         `json:"task_id"`
	TriggerKey    string         `json:"trigger_key"`
	Snapshot      Task           `json:"context"`
	ScheduledAt   time.Time      `json:"scheduled_at"`
	StartedAt     time.Time      `json:"started_at"`
	FinishedAt    *time.Time     `json:"finished_at"`
	Status        string         `json:"status"`
	Error         string         `json:"error"`
	Result
}

type Event struct {
	RunID     string         `json:"run_id"`
	Sequence  int64          `json:"sequence"`
	Type      string         `json:"type"`
	Payload   map[string]any `json:"payload"`
	CreatedAt time.Time      `json:"created_at"`
}

func copyJSON[T any](v T) (out T, err error) {
	b, err := json.Marshal(v)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(b, &out)
	return
}
