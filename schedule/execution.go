package schedule

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Normalize typed tool results and raw JSON before redacting nested fields.
func redact(data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	for k, v := range data {
		switch strings.ToLower(k) {
		case "authorization", "api_key", "apikey", "api-key", "password", "secret", "client_secret", "token", "access_token", "refresh_token", "cookie", "set-cookie", "reasoning_content":
			data[k] = "[REDACTED]"
		default:
			data[k] = redactValue(v)
		}
	}
	return data
}

func redactValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return redact(x)
	case []any:
		for i := range x {
			x[i] = redactValue(x[i])
		}
	}
	return v
}

// Execution is private to one invocation. Memory changes are staged until success.
type Execution struct {
	Run      Run
	Decision *bool
	mu       sync.Mutex
	memory   map[string]any
	record   func(string, map[string]any)
}

func (e *Execution) Memory() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	m, _ := copyJSON(e.memory)
	return m
}

func (e *Execution) Set(key string, value any) error {
	if key == "" {
		return errors.New("schedule: empty memory key")
	}
	normalized, err := copyJSON(value)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.memory == nil {
		e.memory = map[string]any{}
	}
	e.memory[key] = normalized
	return nil
}

func (e *Execution) Record(kind string, data map[string]any) { e.record(kind, data) }
func (s *Scheduler) execute(parent context.Context, run Run, resume *continuation) {
	ctx, cancel := context.WithTimeout(parent, s.cfg.RunTimeout)
	defer cancel()
	var sequence int64
	var eventMu sync.Mutex
	e := &Execution{Run: run}
	e.memory, _ = copyJSON(run.Snapshot.Memory)
	if resume != nil {
		e.Decision = &resume.decision
		sequence = run.EventCount
		e.memory, _ = copyJSON(run.PendingMemory)
	}
	e.record = func(kind string, payload map[string]any) {
		eventMu.Lock()
		defer eventMu.Unlock()
		data, err := copyJSON(payload)
		if err != nil {
			s.report(err)
			data = map[string]any{"serialization_failed": true}
		}
		event := Event{RunID: run.ID, Sequence: sequence + 1, Type: kind, Payload: redact(data), CreatedAt: now()}
		writeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if err := s.cfg.EventStore.Append(writeCtx, event); err != nil {
			s.report(err)
			return
		}
		sequence++
		if s.cfg.OnEvent != nil {
			s.callback(func() { s.cfg.OnEvent(event) })
		}
	}
	e.Record("task.started", map[string]any{"task_id": run.TaskID, "resume": resume != nil})
	result, err := s.invoke(ctx, e)
	if result.Details != nil {
		data, problem := copyJSON(result.Details)
		if problem != nil {
			s.report(problem)
		}
		result.Details = redact(data)
	}
	run.Result = result
	run.PendingMemory = nil
	switch {
	case parent.Err() != nil:
		run.Status = Interrupted
		run.Error = parent.Err().Error()
	case ctx.Err() != nil:
		run.Status = Failed
		run.Error = ctx.Err().Error()
	case err != nil:
		run.Status = Failed
		run.Error = err.Error()
	case result.Checkpoint != "":
		run.Status = Suspended
		run.PendingMemory = e.Memory()
	case e.Decision != nil && !*e.Decision:
		run.Status = Cancelled
	default:
		run.Status = Succeeded
	}
	e.Record("task."+run.Status, map[string]any{"agent_run_id": result.AgentRunID, "error": run.Error})
	run.EventCount = sequence
	final, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer stop()
	s.report(s.finish(final, &run, e.Memory(), 0))
}

func (s *Scheduler) invoke(ctx context.Context, e *Execution) (result Result, err error) {
	defer func() {
		if problem := recover(); problem != nil {
			err = fmt.Errorf("schedule: executor panic: %v", problem)
		}
	}()
	return s.cfg.Executor(ctx, e)
}
