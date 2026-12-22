package schedule

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type Executor func(context.Context, *Execution) (Result, error)

// Config defaults to in-memory storage, UTC, a daily interval and five workers.
// Callbacks are synchronous and must not block or close the scheduler.
type Config struct {
	Store Store
	// EventStore overrides the event sink. If omitted, use Store when it
	// implements EventStore, otherwise keep events in process memory.
	EventStore        EventStore
	DefaultInterval   time.Duration
	PollInterval      time.Duration
	RunTimeout        time.Duration
	Timezone          string
	MaxConcurrentRuns int
	Executor          Executor
	OnEvent           func(Event)
	OnResult          func(Run)
	OnError           func(error)
	// PersistMetadata may whitelist host fields before a task is saved.
	PersistMetadata func(map[string]any) map[string]any
}

type Scheduler struct {
	cfg     Config
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	workers sync.WaitGroup
	slots   chan struct{}
	wake    chan struct{}
}

func New(c Config) (*Scheduler, error) {
	if c.Store == nil {
		c.Store = NewMemoryStore()
	}
	if c.EventStore == nil {
		if events, ok := c.Store.(EventStore); ok {
			c.EventStore = events
		} else {
			c.EventStore = NewMemoryStore()
		}
	}
	if c.DefaultInterval == 0 {
		c.DefaultInterval = 24 * time.Hour
	}
	if c.DefaultInterval < time.Second || c.DefaultInterval%time.Second != 0 {
		return nil, errors.New("schedule: interval must be whole seconds >= 1")
	}
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil {
		return nil, err
	}
	if c.PollInterval <= 0 {
		c.PollInterval = time.Second
	}
	if c.MaxConcurrentRuns <= 0 {
		c.MaxConcurrentRuns = 5
	}
	if c.RunTimeout <= 0 {
		c.RunTimeout = 10 * time.Minute
	}
	return &Scheduler{cfg: c, slots: make(chan struct{}, c.MaxConcurrentRuns), wake: make(chan struct{}, 1)}, nil
}

// Timezone returns the configured fallback for tasks without a time zone.
func (s *Scheduler) Timezone() string { return s.cfg.Timezone }

func (s *Scheduler) Store() Store           { return s.cfg.Store }
func (s *Scheduler) EventStore() EventStore { return s.cfg.EventStore }

// Bind attaches the application executor before starting. A scheduler has one owner.
func (s *Scheduler) Bind(execute Executor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done != nil || s.cfg.Executor != nil || execute == nil {
		return errors.New("schedule: executor already bound or invalid")
	}
	s.cfg.Executor = execute
	return nil
}

func id() string     { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }
func (s *Scheduler) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) report(err error) {
	if err != nil && s.cfg.OnError != nil {
		defer func() { _ = recover() }()
		s.cfg.OnError(err)
	}
}

// Isolate host notification failures from the worker loop.
func (s *Scheduler) callback(fn func()) {
	defer func() {
		if p := recover(); p != nil {
			s.report(fmt.Errorf("schedule: callback panic: %v", p))
		}
	}()
	fn()
}

func (s *Scheduler) save(ctx context.Context, t *Task, r *Run, insert bool) error {
	t.Version++
	t.UpdatedAt = now()
	if t.ActiveRun == "" && (t.Status == Active || t.Status == Paused) && t.LimitReached(t.UpdatedAt) {
		t.Status, t.NextRunAt = Completed, nil
	}
	return s.cfg.Store.Commit(ctx, *t, r, insert)
}

type Definition struct {
	Name        string     `json:"name"`
	Instruction string     `json:"instruction"`
	Schedule    *Rule      `json:"schedule,omitempty"`
	MaxRuns     int64      `json:"max_runs,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	// Update leaves omitted limits unchanged. These flags remove them explicitly.
	ClearMaxRuns   bool `json:"-"`
	ClearExpiresAt bool `json:"-"`
}

func (t *Task) applyLimits(d Definition) error {
	if d.MaxRuns < 0 {
		return errors.New("schedule: max_runs cannot be negative")
	}
	if (d.ClearMaxRuns && d.MaxRuns != 0) || (d.ClearExpiresAt && d.ExpiresAt != nil) {
		return errors.New("schedule: cannot set and clear the same limit")
	}
	if d.MaxRuns > 0 || d.ClearMaxRuns {
		t.MaxRuns = d.MaxRuns
	}
	if d.ClearExpiresAt {
		t.ExpiresAt = nil
	} else if d.ExpiresAt != nil {
		until := d.ExpiresAt.UTC()
		t.ExpiresAt = &until
	}
	return nil
}

func (s *Scheduler) Create(ctx context.Context, c Context, d Definition) (Task, error) {
	if strings.TrimSpace(c.UserID) == "" || strings.TrimSpace(d.Instruction) == "" || strings.TrimSpace(d.Name) == "" {
		return Task{}, errors.New("schedule: user, name and instruction required")
	}
	if s.cfg.PersistMetadata != nil {
		c.Metadata = s.cfg.PersistMetadata(c.Metadata)
	}
	c, err := copyJSON(c)
	if err != nil {
		return Task{}, err
	}
	c.Metadata = redact(c.Metadata)
	rule := Rule{Type: "interval", IntervalSeconds: int64(s.cfg.DefaultInterval / time.Second)}
	if d.Schedule != nil {
		rule = *d.Schedule
	}
	if rule.Timezone == "" {
		rule.Timezone, _ = c.Metadata["timezone"].(string)
	}
	if rule.Timezone == "" {
		rule.Timezone = s.cfg.Timezone
	}
	at := now()
	next, err := rule.Next(at)
	if err != nil {
		return Task{}, err
	}
	t := Task{ID: id(), Context: c, Name: d.Name, Instruction: d.Instruction, Schedule: rule, CreatedAt: at, NextRunAt: &next, Status: Active}
	if err := t.applyLimits(d); err != nil {
		return Task{}, err
	}
	if t.ExpiresAt != nil && !t.ExpiresAt.After(at) {
		return Task{}, errors.New("schedule: expires_at must be in the future")
	}
	err = s.save(ctx, &t, nil, false)
	if err == nil {
		s.notify()
	}
	return t, err
}

func (s *Scheduler) Get(ctx context.Context, user, key string) (Task, error) {
	t, err := s.cfg.Store.Task(ctx, key)
	if err != nil {
		return Task{}, err
	}
	if user == "" || t.UserID != user {
		return Task{}, ErrNotFound
	}
	return t, nil
}

// Update accepts a partial definition and an optional status transition.
// An in-flight run keeps its original snapshot.
func (s *Scheduler) Update(ctx context.Context, user, key string, d Definition, status string) (Task, error) {
	t, err := s.Get(ctx, user, key)
	if err != nil {
		return Task{}, err
	}
	if t.Status == Cancelled || t.Status == Completed {
		return Task{}, errors.New("schedule: task closed")
	}
	if t.ActiveRun == "" && t.LimitReached(now()) {
		if err := s.save(ctx, &t, nil, false); err != nil {
			return Task{}, err
		}
		return Task{}, ErrLimitReached
	}
	if err := t.applyLimits(d); err != nil {
		return Task{}, err
	}
	if d.Name != "" {
		t.Name = d.Name
	}
	if d.Instruction != "" {
		t.Instruction = d.Instruction
	}
	if d.Schedule != nil {
		rule := *d.Schedule
		if rule.Timezone == "" {
			rule.Timezone = t.Schedule.Timezone
		}
		next, err := rule.Next(now())
		if err != nil {
			return Task{}, err
		}
		t.Schedule = rule
		t.NextRunAt = &next
	}
	switch status {
	case "":
	case Active, Paused, Cancelled:
		t.Status = status
		if status == Cancelled {
			t.NextRunAt = nil
		}
	default:
		return Task{}, errors.New("schedule: invalid status")
	}
	err = s.save(ctx, &t, nil, false)
	if err == nil {
		s.notify()
	}
	return t, err
}

// Start checks persisted due work synchronously, then reconciles on changes
// and periodically. Future tasks stay in the indexed store, not a second cache.
func (s *Scheduler) Start(parent context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done != nil || s.cfg.Executor == nil {
		return errors.New("schedule: already started or no executor")
	}
	if err := parent.Err(); err != nil {
		return err
	}
	batch, err := s.cfg.Store.Ready(parent, now(), cap(s.slots))
	if err != nil {
		return err
	}
	s.ctx, s.cancel = context.WithCancel(parent)
	s.done = make(chan struct{})
	go s.loop(s.ctx, batch)
	return nil
}

func (s *Scheduler) Close(ctx context.Context) error {
	s.mu.Lock()
	done := s.done
	if done != nil {
		s.cancel()
	}
	s.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Scheduler) loop(ctx context.Context, batch []Task) {
	defer func() {
		s.mu.Lock()
		s.cancel()
		s.mu.Unlock()
		s.workers.Wait()
		s.mu.Lock()
		close(s.done)
		s.done = nil
		s.mu.Unlock()
	}()
	timer := time.NewTicker(s.cfg.PollInterval)
	defer timer.Stop()
	for {
		for _, t := range batch {
			if ctx.Err() != nil {
				return
			}
			if t.ActiveRun != "" {
				s.report(s.expire(ctx, t))
				continue
			}
			_, err := s.launch(t, false, nil)
			if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrLimitReached) {
				s.report(err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-s.wake:
		}
		batch = nil
		if n := cap(s.slots) - len(s.slots); n > 0 {
			var err error
			batch, err = s.cfg.Store.Ready(ctx, now(), n)
			if err != nil {
				s.report(err)
			}
		}
	}
}

func (s *Scheduler) RunNow(ctx context.Context, user, key string) (Run, error) {
	t, err := s.Get(ctx, user, key)
	if err != nil {
		return Run{}, err
	}
	return s.launch(t, true, nil)
}

// Decide continues a suspended run after the host verifies the approver.
func (s *Scheduler) Decide(ctx context.Context, user, runID string, decision bool) (Run, error) {
	r, err := s.cfg.Store.Run(ctx, runID)
	if err != nil {
		return Run{}, err
	}
	t, err := s.Get(ctx, user, r.TaskID)
	if err != nil {
		return Run{}, err
	}
	if r.Status != Suspended || t.ActiveRun != r.ID || (t.Status == Cancelled && decision) {
		return Run{}, ErrConflict
	}
	return s.launch(t, false, &continuation{r, decision})
}

type continuation struct {
	run      Run
	decision bool
}

func (s *Scheduler) launch(t Task, manual bool, resume *continuation) (Run, error) {
	s.mu.Lock()
	if s.done == nil || s.ctx.Err() != nil {
		s.mu.Unlock()
		return Run{}, errors.New("schedule: stopped")
	}
	select {
	case s.slots <- struct{}{}:
	default:
		s.mu.Unlock()
		return Run{}, errors.New("schedule: busy")
	}
	ctx := s.ctx
	s.workers.Add(1)
	s.mu.Unlock()
	release := func() { <-s.slots; s.workers.Done() }
	run, err := s.claim(ctx, t, manual, resume)
	if err != nil {
		release()
		return Run{}, err
	}
	private, err := copyJSON(run)
	if err != nil {
		release()
		return Run{}, err
	}
	go func() { defer func() { release(); s.notify() }(); s.execute(ctx, private, resume) }()
	return run, nil
}

func (s *Scheduler) claim(ctx context.Context, t Task, manual bool, resume *continuation) (Run, error) {
	at := now()
	r := Run{ID: id(), TaskID: t.ID, Snapshot: t, StartedAt: at, ScheduledAt: at, Status: Running}
	if resume != nil {
		r = resume.run
		r.Status = Running
	} else {
		// Check again at claim time. A queued task may have expired since Ready.
		if t.ActiveRun == "" && (t.Status == Active || t.Status == Paused) && t.LimitReached(at) {
			if err := s.save(ctx, &t, nil, false); err != nil {
				return Run{}, err
			}
			return Run{}, ErrLimitReached
		}
		if t.ActiveRun != "" || t.Status != Active {
			return Run{}, ErrConflict
		}
		if manual {
			r.TriggerKey = "manual:" + r.ID
		} else {
			if t.NextRunAt == nil || t.NextRunAt.After(at) {
				return Run{}, ErrConflict
			}
			r.ScheduledAt = *t.NextRunAt
			r.TriggerKey = "scheduled:" + r.ScheduledAt.Format(time.RFC3339Nano)
			t.ScheduledRunCount++
			t.NextRunAt = nil
			// Keep the next candidate until finish: limits may be extended
			// during execution or while awaiting approval.
			if t.Schedule.Type != "once" {
				base := at
				if t.Schedule.Type == "interval" {
					period := time.Duration(t.Schedule.IntervalSeconds) * time.Second
					base = at.Add(-(at.Sub(r.ScheduledAt) % period))
				}
				next, err := t.Schedule.Next(base)
				if err != nil {
					return Run{}, err
				}
				t.NextRunAt = &next
			}
		}
		t.LastRunAt = &at
		t.RunCount++
	}
	lease := at.Add(s.cfg.RunTimeout + time.Minute)
	t.ActiveRun = r.ID
	t.LeaseUntil = &lease
	if err := s.save(ctx, &t, &r, resume == nil); err != nil {
		return Run{}, err
	}
	return r, nil
}

func (s *Scheduler) expire(ctx context.Context, t Task) error {
	r, err := s.cfg.Store.Run(ctx, t.ActiveRun)
	if err != nil {
		return err
	}
	if r.Status != Running {
		return ErrConflict
	}
	r.Status = Interrupted
	r.Error = "execution lease expired"
	return s.finish(ctx, &r, nil, t.Version)
}

func (s *Scheduler) finish(ctx context.Context, r *Run, memory map[string]any, expiredVersion int64) error {
	for range 4 {
		t, err := s.cfg.Store.Task(ctx, r.TaskID)
		if err != nil {
			return err
		}
		if t.ActiveRun != r.ID || (expiredVersion != 0 && expiredVersion != t.Version) {
			return ErrConflict
		}
		at := now()
		t.LeaseUntil = nil
		if r.Status != Suspended {
			r.FinishedAt = &at
			t.ActiveRun = ""
			if r.Status == Succeeded {
				t.LastSuccessAt = &at
				t.Memory = memory
			} else {
				t.FailureCount++
			}
			if t.NextRunAt == nil && t.Status != Cancelled {
				t.Status = Completed
			}
		}
		err = s.save(ctx, &t, r, false)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return fmt.Errorf("schedule: finish run: %w", err)
		}
		if s.cfg.OnResult != nil {
			s.callback(func() { s.cfg.OnResult(*r) })
		}
		return nil
	}
	return ErrConflict
}
