package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cocoyes/zhizhi-agent-runtime/internal/budget"
)

// Limits apply to one session. Zero means unlimited. Timeout starts at first use.
type Limits struct {
	Requests     int
	ExtractPages int
	CrawlPages   int
	PlannerCalls int
	Parallel     int
	Timeout      time.Duration
	// Leave this much of the parent's deadline and model budget for the answer.
	AnswerTime  time.Duration
	AnswerCalls int
}

type Stats struct {
	Requests        int   `json:"requests"`
	ExtractPages    int   `json:"extract_pages"`
	CrawlPages      int   `json:"crawl_pages"`
	PlannerCalls    int   `json:"planner_calls"`
	CacheHits       int   `json:"cache_hits"`
	FirstEvidenceMS int64 `json:"first_evidence_ms"`
	DurationMS      int64 `json:"duration_ms"`
}

type ProviderError struct {
	StatusCode int
	RetryAt    time.Time
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("search: HTTP %d %s", e.StatusCode, http.StatusText(e.StatusCode))
}

var (
	errPlanner = errors.New("planner_error")
	errLimit   = errors.New("budget_exhausted")
	errPolicy  = errors.New("policy_denied")
)

func reason(err error) string {
	var p *ProviderError
	switch {
	case errors.Is(err, errPlanner):
		return "planner_error"
	case errors.Is(err, errLimit), errors.Is(err, budget.Exceeded):
		return "budget_exhausted"
	case errors.Is(err, errPolicy):
		return "policy_denied"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &p) && p.StatusCode == 429:
		return "rate_limited"
	default:
		return "provider_error"
	}
}

func (s *session) remaining(maxCalls int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limits.Requests > 0 {
		return min(maxCalls, s.limits.Requests-s.used.Requests)
	}
	return maxCalls
}

func retryable(err error) bool {
	var p *ProviderError
	if errors.As(err, &p) {
		return p.StatusCode >= 500 || p.StatusCode == 408
	}
	return reason(err) == "provider_error" || reason(err) == "timeout"
}

type flight struct {
	canceled bool
	done     chan struct{}
	result   response
}
type session struct {
	mu              sync.Mutex
	limits          Limits
	used            Stats
	slots           chan struct{}
	pending         map[string]*flight
	cache           map[string]response
	deadline, retry time.Time
}

type sessionKey struct{ engine *Engine }

// WithSession shares requests and limits across Search calls on this engine.
// Keep the returned context scoped to a single trusted Run and policy scope.
func (e *Engine) WithSession(ctx context.Context) context.Context {
	return context.WithValue(ctx, sessionKey{e}, newSession(e.c.Limits))
}
func newSession(l Limits) *session {
	s := &session{limits: l, pending: make(map[string]*flight), cache: make(map[string]response)}
	if l.Parallel > 0 {
		s.slots = make(chan struct{}, l.Parallel)
	}
	return s
}

func (s *session) start(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	end := now.Add(timeout)
	if s.limits.Timeout > 0 {
		if s.deadline.IsZero() {
			s.deadline = now.Add(s.limits.Timeout)
		}
		if s.deadline.Before(end) {
			end = s.deadline
		}
	}
	if d, ok := parent.Deadline(); ok && s.limits.AnswerTime > 0 && d.Add(-s.limits.AnswerTime).Before(end) {
		end = d.Add(-s.limits.AnswerTime)
	}
	return context.WithDeadline(parent, end)
}

func (s *session) plan() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limits.PlannerCalls > 0 && s.used.PlannerCalls >= s.limits.PlannerCalls {
		return errLimit
	}
	s.used.PlannerCalls++
	return nil
}

func (s *session) releasePlan() {
	s.mu.Lock()
	s.used.PlannerCalls--
	s.mu.Unlock()
}

func requestKey(q Query) string {
	// Page operations carry instructions but no keyword search filters.
	if q.Action != ActionSearch {
		q.Language, q.Country, q.Topic, q.TimeRange = "", "", "", ""
	}
	q.Query = strings.Join(strings.Fields(q.Query), " ")
	data, _ := json.Marshal(q)
	return string(data)
}

func cost(q Query) (int, int) {
	switch q.Action {
	case ActionExtract:
		return len(q.URLs), 0
	case ActionCrawl:
		return 0, q.MaxResults
	}
	return 0, 0
}

func (s *session) reserve(ctx context.Context, q Query) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if time.Now().Before(s.retry) {
		return &ProviderError{StatusCode: 429, RetryAt: s.retry}
	}
	x, c := cost(q)
	l, u := s.limits, &s.used
	if l.Requests > 0 && u.Requests >= l.Requests || l.ExtractPages > 0 && u.ExtractPages+x > l.ExtractPages || l.CrawlPages > 0 && u.CrawlPages+c > l.CrawlPages {
		return errLimit
	}
	u.Requests++
	u.ExtractPages += x
	u.CrawlPages += c
	return nil
}

func (s *session) dispatch(ctx context.Context, e *Engine, q Query) (r response) {
	key := requestKey(q)
	s.mu.Lock()
	if hit, ok := s.cache[key]; ok {
		s.mu.Unlock()
		hit.cached = true
		hit.sent = false
		return hit
	}
	if f := s.pending[key]; f != nil {
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return response{err: ctx.Err()}
		case <-f.done:
			r = f.result
			// A short-lived caller must not cancel another caller's work.
			if ctx.Err() == nil && f.canceled {
				return s.dispatch(ctx, e, q)
			}
			r.sent = false
			r.cached = true
			return r
		}
	}
	f := &flight{done: make(chan struct{})}
	s.pending[key] = f
	s.mu.Unlock()
	defer func() {
		var cached response
		if r.err == nil {
			cached = r.bounded(q.MaxResults)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.pending, key)
		f.canceled = ctx.Err() != nil && errors.Is(r.err, ctx.Err())
		f.result = r
		if r.err == nil && len(s.cache) < 128 {
			s.cache[key] = cached
		}
		close(f.done)
	}()
	return s.invoke(ctx, e, q)
}

func (r response) bounded(limit int) response {
	// Retain only the bounded material the engine can use.
	cached := r
	cached.items = slices.Clone(r.items[:min(len(r.items), limit)])
	cached.links = slices.Clone(r.links[:min(len(r.links), limit)])
	for i := range cached.items {
		item := &cached.items[i]
		item.Content = truncate(item.Content, 3000)
		item.Title = truncate(item.Title, 300)
	}
	return cached
}

func (s *session) invoke(ctx context.Context, e *Engine, q Query) (r response) {
	if s.slots != nil {
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		case <-ctx.Done():
			return response{err: ctx.Err()}
		}
	}
	if err := s.reserve(ctx, q); err != nil {
		return response{err: err}
	}
	r.sent = true
	defer func() {
		r.checked = time.Now().UTC()
		if recover() != nil {
			r.err = errors.New("search: provider panic")
		}
	}()
	site := SiteRequest{URL: q.URL, Instructions: q.Query, Limit: q.MaxResults, MaxDepth: e.c.MaxDepth, Advanced: q.Advanced}
	switch q.Action {
	case ActionSearch:
		r.items, r.err = e.c.Provider.Search(ctx, q)
	case ActionExtract:
		r.items, r.err = e.extractor.Extract(ctx, ExtractRequest{URLs: q.URLs, Query: q.Query, Advanced: q.Advanced})
	case ActionMap:
		r.links, r.err = e.mapper.Map(ctx, site)
	case ActionCrawl:
		r.items, r.err = e.crawler.Crawl(ctx, site)
	}
	var p *ProviderError
	if errors.As(r.err, &p) && p.StatusCode == 429 {
		s.mu.Lock()
		until := p.RetryAt
		if until.IsZero() {
			until = time.Now().Add(time.Second)
		}
		if until.After(s.retry) {
			s.retry = until
		}
		s.mu.Unlock()
	}
	return r
}
