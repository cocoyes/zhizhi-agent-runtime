// Package search plans bounded, evidence-driven web searches.
package search

import (
	"context"
	"errors"
	"fmt"

	"slices"

	"strings"
	"sync/atomic"
	"time"

	"github.com/cocoyes/zhizhi-agent-runtime/internal/prompttime"
	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/observe"
)

type Mode string

const (
	Auto Mode = "auto"
	Fast Mode = "fast"
	Deep Mode = "deep"
)

// Query represents one provider call. An omitted action means keyword search.
type Query struct {
	Action     Action   `json:"action,omitempty"`
	URL        string   `json:"url,omitempty"`  // map or crawl
	URLs       []string `json:"urls,omitempty"` // extract
	Query      string   `json:"query"`
	Country    string   `json:"country,omitempty"`
	Language   string   `json:"language,omitempty"`
	Topic      string   `json:"topic,omitempty"`
	TimeRange  string   `json:"time_range,omitempty"`
	MaxResults int      `json:"max_results,omitempty"`
	Advanced   bool     `json:"advanced,omitempty"`
}

type Result struct {
	SourceID      string  `json:"source_id,omitempty"`
	CheckedAt     string  `json:"checked_at,omitempty"`
	Source        Action  `json:"source,omitempty"`
	URL           string  `json:"url"`
	Favicon       string  `json:"favicon,omitempty"`
	Title         string  `json:"title"`
	Content       string  `json:"content"`
	Score         float64 `json:"score"`
	PublishedDate string  `json:"published_date,omitempty"`
}

// Provider implementations must support concurrent calls and respect cancellation.
type Provider interface {
	Search(context.Context, Query) ([]Result, error)
}

// Outbound contains either the planner messages or a provider query.
// Policy may redact fields or return an error to deny the operation.
type Outbound struct {
	Planner       bool
	System, Input string
	Query         Query
}
type Policy func(context.Context, Outbound) (Outbound, error)
type CitationMode string

const (
	CiteURLs     CitationMode = ""
	CiteInHost   CitationMode = "host"
	CiteFlexible CitationMode = "flexible"
)

type Status string

const (
	Success     Status = "success"
	Partial     Status = "partial"
	Empty       Status = "empty"
	Unavailable Status = "unavailable"
)

type Config struct {
	Limits       Limits
	Policy       Policy
	Citation     CitationMode
	DomainPrompt string
	// QuickStart selects a first Auto action. Return "" for normal planning.
	QuickStart func(Request) Action
	// Sufficient lets Auto stop before another planning call when evidence is adequate.
	Sufficient func(Request, []Result) bool
	// Rank runs after collection, before content clipping. Higher scores sort first.
	Rank func(Result) float64
	// StrictErrors returns an error alongside reports on timeout or unavailability.
	StrictErrors     bool
	Provider         Provider
	Model            model.Model
	Mode             Mode
	MaxRounds        int
	MaxQueries       int
	MaxParallel      int
	MaxResults       int
	MaxEvidenceChars int // combined content budget for the planner and final report
	MaxPerRound      int
	MaxDepth         int  // maximum site traversal depth for map and crawl
	SearchOnly       bool // disable optional provider capabilities
	Timeout          time.Duration
	Prompt           string
	Observer         observe.Observer
}

type Request struct {
	Query     string   `json:"query"`
	URLs      []string `json:"urls,omitempty"`
	Focus     string   `json:"focus,omitempty"`
	TimeRange string   `json:"time_range,omitempty"`
}

type Report struct {
	Status     Status   `json:"status"`
	SearchID   string   `json:"search_id"`
	Stats      Stats    `json:"stats"`
	RetryAt    string   `json:"retry_at,omitempty"`
	Results    []Result `json:"results"`
	Links      []string `json:"links,omitempty"` // discovered URLs, not page evidence
	StopReason string   `json:"stop_reason,omitempty"`
	Queries    []Query  `json:"queries"`
	Warnings   []string `json:"warnings,omitempty"`
}

type Engine struct {
	c         Config
	extractor Extractor
	mapper    Mapper
	crawler   Crawler
}

func New(c Config) (*Engine, error) {
	if c.Provider == nil {
		return nil, errors.New("search: provider required")
	}
	if c.Mode == "" {
		c.Mode = Auto
	}
	if c.Mode != Auto && c.Mode != Fast && c.Mode != Deep {
		return nil, errors.New("search: invalid mode")
	}
	if c.Mode != Fast && c.Model == nil {
		return nil, errors.New("search: planning model required")
	}
	if c.MaxRounds <= 0 {
		c.MaxRounds = 2
		if c.Mode == Deep {
			c.MaxRounds = 4
		}
	}
	if c.MaxQueries <= 0 {
		c.MaxQueries = 6
		if c.Mode == Deep {
			c.MaxQueries = 12
		}
	}
	if c.MaxPerRound <= 0 {
		c.MaxPerRound = 4
	}
	if c.MaxParallel <= 0 {
		c.MaxParallel = 3
	}
	if c.MaxResults <= 0 {
		c.MaxResults = 5
	}
	if c.MaxEvidenceChars <= 0 {
		c.MaxEvidenceChars = 24000
	}
	if c.MaxDepth <= 0 {
		c.MaxDepth = 1
		if c.Mode == Deep {
			c.MaxDepth = 2
		}
	}
	if c.Timeout <= 0 {
		c.Timeout = 30 * time.Second
	}
	if c.Prompt == "" {
		c.Prompt = DefaultPrompt
	}
	e := &Engine{c: c}
	if c.Mode != Fast && !c.SearchOnly {
		e.extractor, _ = c.Provider.(Extractor)
		e.mapper, _ = c.Provider.(Mapper)
		e.crawler, _ = c.Provider.(Crawler)
	}
	return e, nil
}

var searchSequence atomic.Uint64

// Search accepts only location hints from metadata. The observer is scoped to this call.
func (e *Engine) Search(ctx context.Context, in Request, metadata map[string]any, observer observe.Observer) (out Report, err error) {
	if strings.TrimSpace(in.Query) == "" {
		return out, errors.New("search: empty query")
	}
	out.Results = []Result{}
	c := e.c
	parent := ctx
	start := time.Now()
	out.SearchID = fmt.Sprintf("search-%d", searchSequence.Add(1))
	s, _ := ctx.Value(sessionKey{e}).(*session)
	if s == nil {
		s = newSession(c.Limits)
	}
	ctx, cancel := s.start(parent, c.Timeout)
	events := progress{configured: c.Observer, observer: observer, start: start, stats: &out.Stats, searchID: out.SearchID, round: 1, redact: c.Policy != nil}
	var failure error
	// Keep retryable failures only until the same operation succeeds.
	unresolved := map[string]error{}
	fail := func(problem error) {
		if failure == nil || reason(failure) == "provider_error" {
			failure = problem
		}
		var pe *ProviderError
		if errors.As(problem, &pe) && !pe.RetryAt.IsZero() {
			out.RetryAt = pe.RetryAt.UTC().Format(time.RFC3339)
		}
	}
	defer cancel()
	emit := events.emit
	emit("started", nil)
	defer func() { err = events.finish(parent, ctx, c, &out, failure) }()
	hints := map[string]string{}
	for _, key := range []string{"country", "region", "city", "language"} {
		if s, ok := metadata[key].(string); ok {
			hints[key] = s
		}
	}
	now := prompttime.Now(ctx, metadata)
	prompt := c.Prompt + "\n" + c.DomainPrompt + e.actionPrompt() + "\n\n" + prompttime.Format(now)
	state := newResearch(in)
	planning := planningContext{session: s, request: in, prompt: prompt, now: now, hints: hints, seeds: state.seeds}
	out.StopReason = "round_limit"
	stalled := false
	for round := 0; round < c.MaxRounds; round++ {
		events.round = round + 1
		if ctx.Err() != nil {
			break
		}
		before := out.Stats.PlannerCalls
		batch, err := e.planRound(ctx, planning, &out, round)
		if out.Stats.PlannerCalls > before {
			emit("planner.completed", map[string]any{"calls": out.Stats.PlannerCalls, "failed": err != nil || out.StopReason == "planner_error"})
		}
		if err != nil {
			fail(err)
			break
		}
		if out.StopReason == "planner_error" {
			// The planner returned no new work after a refinement failure.
			fail(errPlanner)
		}
		if len(batch) == 0 {
			break
		}
		limit := min(c.MaxPerRound, c.MaxQueries-len(out.Queries))
		queries, rejected, denied := e.prepare(ctx, state, batch, in, limit)
		if denied {
			fail(errPolicy)
			out.Warnings = append(out.Warnings, "policy_denied")
		}
		if rejected {
			out.Warnings = append(out.Warnings, fmt.Sprintf("Planning round %d: ignored unsupported action or invalid target", round+1))
		}
		if len(queries) == 0 {
			if round > 0 || denied {
				out.StopReason = "no_new_actions"
				break
			}
			queries, _, denied = e.prepare(ctx, state, planning.fallback(), in, limit)
			if denied {
				fail(errPolicy)
				break
			}
		}
		// Keep the observation payload separate from policy-approved targets.
		planned := slices.Clone(queries)
		for i := range planned {
			planned[i].URLs = slices.Clone(planned[i].URLs)
		}
		emit("planned", map[string]any{"queries": planned})
		out.Queries = append(out.Queries, queries...)
		for _, q := range queries {
			emit("query.started", map[string]any{"action": string(q.Action), "query": q.Query, "url": q.URL, "urls": slices.Clone(q.URLs)})
		}
		progress := 0
		preview := state.preview(&out)
		responses := e.execute(ctx, s, queries, func(q Query, r response) {
			preview(q, r, events.evidence)
		})
		for i, response := range responses {
			q := queries[i]
			if response.sent {
				out.Stats.Requests++
				x, crawl := cost(q)
				out.Stats.ExtractPages += x
				out.Stats.CrawlPages += crawl
			}
			if response.cached {
				out.Stats.CacheHits++
			}
			added := state.merge(&out, q, response)
			progress += added
			planning.outcomes = append(planning.outcomes, outcome{Added: added, Failed: response.err != nil})
			kind := "query.completed"
			if response.err != nil {
				if retryable(response.err) {
					key := requestKey(q)
					unresolved[key] = response.err
					delete(state.seen, key)
				} else {
					fail(response.err)
				}
				out.Warnings = append(out.Warnings, fmt.Sprintf("%s: %s", q.Action, reason(response.err)))
				kind = "query.failed"
			} else {
				delete(unresolved, requestKey(q))
			}
			emit(kind, map[string]any{"action": string(q.Action), "query": q.Query, "count": len(response.items) + len(response.links), "added": added})
		}
		if ctx.Err() != nil {
			break
		}
		if failure != nil && (reason(failure) == "rate_limited" || reason(failure) == "budget_exhausted" || reason(failure) == "policy_denied") {
			break
		}
		if c.Mode == Fast {
			out.StopReason = "fast"
			break
		}
		if c.Mode == Auto && failure == nil && len(unresolved) == 0 && len(out.Results) > 0 && c.Sufficient != nil && c.Sufficient(in, slices.Clone(out.Results)) {
			out.StopReason = "sufficient"
			break
		}
		if len(out.Queries) == c.MaxQueries {
			out.StopReason = "request_limit"
			break
		}
		if progress == 0 && stalled {
			out.StopReason = "no_progress"
			break
		}
		stalled = progress == 0
	}
	for _, q := range out.Queries {
		if problem := unresolved[requestKey(q)]; problem != nil {
			fail(problem)
		}
	}
	return out, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for i := range s {
		if n == 0 {
			return strings.Clone(s[:i])
		}
		n--
	}
	return s
}
