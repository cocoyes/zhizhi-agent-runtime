package schedule

import (
	"context"
	"sort"
	"sync"
	"time"
)

type MemoryStore struct {
	mu       sync.RWMutex
	tasks    map[string]Task
	runs     map[string]Run
	events   map[string][]Event
	triggers map[[2]string]bool
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{tasks: map[string]Task{}, runs: map[string]Run{}, events: map[string][]Event{}, triggers: map[[2]string]bool{}}
}

func (s *MemoryStore) Commit(ctx context.Context, t Task, r *Run, insert bool) error {
	t, err := copyJSON(t)
	if err != nil {
		return err
	}
	r, err = copyJSON(r)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.tasks[t.ID].Version+1 != t.Version {
		return ErrConflict
	}
	if r != nil {
		old, exists := s.runs[r.ID]
		if r.TaskID != t.ID || exists == insert || (exists && (old.TaskID != r.TaskID || old.TriggerKey != r.TriggerKey)) {
			return ErrConflict
		}
		if insert {
			key := [2]string{t.ID, r.TriggerKey}
			if s.triggers[key] {
				return ErrConflict
			}
			s.triggers[key] = true
		}
		s.runs[r.ID] = *r
	}
	s.tasks[t.ID] = t
	return nil
}

func (s *MemoryStore) Task(ctx context.Context, id string) (Task, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tasks[id]
	if !ok {
		return Task{}, ErrNotFound
	}
	return copyJSON(t)
}

func page[T any](items []T, offset, limit int) ([]T, error) {
	offset = min(len(items), max(0, offset))
	return copyJSON(items[offset : offset+min(len(items)-offset, max(0, limit))])
}

func (s *MemoryStore) List(ctx context.Context, user string, offset, limit int) ([]Task, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var items []Task
	for _, t := range s.tasks {
		if t.UserID == user {
			items = append(items, t)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return page(items, offset, limit)
}

func (s *MemoryStore) Ready(ctx context.Context, now time.Time, limit int) ([]Task, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var items []Task
	for _, t := range s.tasks {
		if t.ReadyAt(now) {
			items = append(items, t)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].UpdatedAt.Before(items[j].UpdatedAt) })
	return page(items, 0, limit)
}

func (s *MemoryStore) Run(ctx context.Context, id string) (Run, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.runs[id]
	if !ok {
		return Run{}, ErrNotFound
	}
	return copyJSON(r)
}

func (s *MemoryStore) History(ctx context.Context, id string, offset, limit int) ([]Run, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var items []Run
	for _, r := range s.runs {
		if r.TaskID == id {
			items = append(items, r)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].StartedAt.After(items[j].StartedAt) })
	return page(items, offset, limit)
}

func (s *MemoryStore) Append(ctx context.Context, e Event) error {
	e, err := copyJSON(e)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	existing := s.events[e.RunID]
	if e.Sequence <= 0 || len(existing) > 0 && existing[len(existing)-1].Sequence >= e.Sequence {
		return ErrConflict
	}
	s.events[e.RunID] = append(s.events[e.RunID], e)
	return nil
}

func (s *MemoryStore) Events(ctx context.Context, id string, after int64, limit int) ([]Event, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	events := s.events[id]
	start := sort.Search(len(events), func(i int) bool { return events[i].Sequence > after })
	return page(events, start, limit)
}
