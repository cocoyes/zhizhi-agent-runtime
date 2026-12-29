// Package search plans bounded, evidence-driven web searches.
package search

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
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
	Source        Action  `json:"source,omitempty"`
	URL           string  `json:"url"`
	Title         string  `json:"title"`
	Content       string  `json:"content"`
	Score         float64 `json:"score"`
	PublishedDate string  `json:"published_date,omitempty"`
}

// Provider implementations must support concurrent calls and respect cancellation.
type Provider interface {
	Search(context.Context, Query) ([]Result, error)
}

type Config struct {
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

// Search accepts only location hints from metadata. The observer is scoped to this call.
func (e *Engine) Search(ctx context.Context, in Request, metadata map[string]any, observer observe.Observer) (out Report, err error) {
	if strings.TrimSpace(in.Query) == "" {
		return out, errors.New("search: empty query")
	}
	out.Results = []Result{}
	c := e.c
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	emit := func(kind string, data map[string]any) {
		ev := observe.Event{Time: time.Now().UTC(), Type: "search." + kind, Data: data}
		if c.Observer != nil {
			c.Observer.Observe(ev)
		}
		if observer != nil {
			observer.Observe(ev)
		}
	}
	emit("started", nil)
	defer func() {
		kind := "completed"
		if err != nil {
			kind = "failed"
			if ctx.Err() != nil {
				out.StopReason = ctx.Err().Error()
			}
		}
		emit(kind, map[string]any{"results": len(out.Results), "links": len(out.Links), "calls": len(out.Queries), "stop_reason": out.StopReason})
	}()
	hints := map[string]string{}
	for _, key := range []string{"country", "region", "city", "language"} {
		if s, ok := metadata[key].(string); ok {
			hints[key] = s
		}
	}
	now := prompttime.Now(ctx, metadata)
	prompt := c.Prompt + e.actionPrompt() + "\n\n" + prompttime.Format(now)
	state := newResearch(in)
	planning := planningContext{request: in, prompt: prompt, now: now, hints: hints, seeds: state.seeds}
	out.StopReason = "round_limit"
	stalled := false
	for round := 0; round < c.MaxRounds; round++ {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		batch, err := e.planRound(ctx, planning, &out, round)
		if err != nil {
			return out, err
		}
		if len(batch) == 0 {
			break
		}
		limit := min(c.MaxPerRound, c.MaxQueries-len(out.Queries))
		queries, rejected := e.prepare(state, batch, in, limit)
		if rejected {
			out.Warnings = append(out.Warnings, fmt.Sprintf("Planning round %d: ignored unsupported action or invalid target", round+1))
		}
		if len(queries) == 0 {
			if round > 0 {
				out.StopReason = "no_new_actions"
				break
			}
			queries, _ = e.prepare(state, planning.fallback(), in, limit)
		}
		emit("planned", map[string]any{"round": round + 1, "queries": queries})
		out.Queries = append(out.Queries, queries...)
		for _, q := range queries {
			emit("query.started", map[string]any{"action": string(q.Action), "query": q.Query, "url": q.URL, "urls": q.URLs})
		}
		progress := 0
		for i, response := range e.execute(ctx, queries) {
			q := queries[i]
			added := state.merge(&out, q, response)
			progress += added
			planning.outcomes = append(planning.outcomes, outcome{Added: added, Failed: response.err != nil})
			kind := "query.completed"
			if response.err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("%s: %v", q.Action, response.err))
				kind = "query.failed"
			}
			emit(kind, map[string]any{"action": string(q.Action), "query": q.Query, "count": len(response.items) + len(response.links), "added": added})
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if c.Mode == Fast {
			out.StopReason = "fast"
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
	sort.SliceStable(out.Results, func(i, j int) bool { return out.Results[i].Score > out.Results[j].Score })
	boundContent(out.Results, c.MaxEvidenceChars, 3000)
	if len(out.Results) == 0 && len(out.Links) == 0 && len(out.Warnings) > 0 {
		return out, fmt.Errorf("search: %s", strings.Join(out.Warnings, ", "))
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
