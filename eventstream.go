package zhizhi

import (
	"context"
	"io"
	"strings"
	"sync"

	"github.com/cocoyes/zhizhi-agent-runtime/observe"
	"github.com/cocoyes/zhizhi-agent-runtime/tool"
)

type asyncRunStream struct {
	events         chan Event
	cancel         context.CancelFunc
	once           sync.Once
	onDone         func()
	terminalErr    error
	errorDelivered bool
}

func newAsyncRunStream(ctx context.Context, r *runtime, req Request, cfg runConfig, registry *tool.Registry, onDone func()) EventStream {
	runCtx, cancel := context.WithCancel(ctx)
	result := &asyncRunStream{events: make(chan Event, 64), cancel: cancel, onDone: onDone}
	bridge := observe.Func(func(value observe.Event) {
		eventType := EventType(value.Type)
		switch value.Type {
		case "planner.completed":
			eventType = EventPlanCreated
		case "model.request", "planner.model.request", "replan.model.request", "final_composer.started":
			eventType = EventModelStarted
		}
		event := Event{Type: eventType, RunID: value.RunID, Data: publicEventData(value)}
		select {
		case result.events <- event:
		case <-runCtx.Done():
		}
	})
	go func() {
		defer result.once.Do(result.onDone)
		defer close(result.events)
		runID, err := r.nextRunID()
		if err == nil {
			r.runObservers.Store(runID, observe.Multi(cfg.observer, bridge))
			defer r.runObservers.Delete(runID)
			r.observeBudget(runCtx, runID)
			r.emit(observe.Event{Type: "run.started", RunID: runID})
		}
		var response *Response
		if err == nil {
			response, err = r.runComplex(r.extensionContext(runCtx, req, cfg, runID), req, runID, registry, cfg)
		}
		if err != nil {
			err = standardizeError("agent.stream", err)
			result.terminalErr = err
			code := "RUNTIME_ERROR"
			if typed, ok := err.(*RuntimeError); ok {
				code = typed.Code
			}
			select {
			case result.events <- Event{Type: EventRunFailed, RunID: runID, Data: map[string]any{"error": "operation_failed", "code": code}}:
			case <-runCtx.Done():
			}
			return
		}
		select {
		case result.events <- Event{Type: EventRunCompleted, RunID: response.RunID, Response: response}:
		case <-runCtx.Done():
		}
	}()
	return result
}
func (s *asyncRunStream) Recv(ctx context.Context) (event Event, returnErr error) {
	defer func() { returnErr = standardizeError("agent.stream.recv", returnErr) }()
	select {
	case value, ok := <-s.events:
		if !ok {
			if s.terminalErr != nil && !s.errorDelivered {
				s.errorDelivered = true
				return Event{}, s.terminalErr
			}
			return Event{}, io.EOF
		}
		return value, nil
	case <-ctx.Done():
		return Event{}, ctx.Err()
	}
}
func (s *asyncRunStream) Close() error { s.cancel(); s.once.Do(s.onDone); return nil }

func publicEventData(value observe.Event) map[string]any {
	data := value.Data
	if strings.HasPrefix(value.Type, "search.") {
		data = map[string]any{}
		for _, key := range []string{"search_id", "failed", "round", "sequence", "action", "count", "added", "status", "stats", "results", "links", "calls", "stop_reason", "source_id", "evidence_kind", "published_date", "checked_at", "title"} {
			if v, ok := value.Data[key]; ok {
				data[key] = v
			}
		}
		if value.Type == "search.evidence.upserted" {
			if u, ok := value.Data["url"]; ok {
				data["url"] = u
				data["favicon"] = value.Data["favicon"]
			}
		}
	}

	return data
}

// While a search batch runs, the worker owns the tool and model state.
// Recv only reads the event channel until close hands ownership back.
type searchBatch struct {
	updates chan Event
	last    Event
	err     error
}

func (s *eventStream) startSearchBatch() {
	b := &searchBatch{updates: make(chan Event, 16)}
	s.batch = b
	go func() {
		defer close(b.updates)
		forward := func(e Event) {
			select {
			case b.updates <- e:
			case <-s.ctx.Done():
			}
		}
		scopeValue := scope(s.ctx)
		observer := scopeValue.observer
		scopeValue.observer = observe.Func(func(ev observe.Event) {
			observer.Observe(ev)
			if ev.Type == string(EventSearchEvidence) {
				forward(Event{Type: EventSearchEvidence, RunID: s.runID, ToolID: "smart_search", Data: publicEventData(ev)})
			}
		})
		ctx := context.WithValue(s.ctx, scopeKey{}, scopeValue)
		b.last, b.err = s.finishToolCalls(ctx, forward)
	}()
}

func (s *eventStream) recvSearch(ctx context.Context) (Event, error) {
	b := s.batch
	select {
	case <-ctx.Done():
		return Event{}, ctx.Err()
	case event, ok := <-b.updates:
		if ok {
			return event, nil
		}
		s.batch = nil
		if b.err != nil {
			return s.deliver(s.failureEvent(b.err))
		}
		return b.last, nil
	}
}
