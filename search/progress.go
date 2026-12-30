package search

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"time"

	"github.com/cocoyes/zhizhi-agent-runtime/observe"
)

// Only the coordinating goroutine updates progress and delivers events.
type progress struct {
	configured, observer observe.Observer
	start                time.Time
	stats                *Stats
	searchID             string
	sequence, round      int
	first, redact        bool
}

func (o *progress) emit(kind string, data map[string]any) {
	o.sequence++

	if data == nil {
		data = map[string]any{}
	}
	data["search_id"] = o.searchID
	data["sequence"] = o.sequence
	data["round"] = o.round
	if o.redact && kind != "evidence.upserted" {
		delete(data, "query")
		delete(data, "queries")
		delete(data, "url")
		delete(data, "urls")
	}
	ev := observe.Event{Time: time.Now().UTC(), Type: "search." + kind, Data: data}
	if o.configured != nil {
		o.configured.Observe(ev)
	}
	if o.observer != nil {
		o.observer.Observe(ev)
	}
}

func (o *progress) evidence(item Result) {
	if !o.first {
		o.first = true
		o.stats.FirstEvidenceMS = time.Since(o.start).Milliseconds()
	}
	kind := "snippet"
	if item.Source != ActionSearch {
		kind = "page"
	}
	u, _ := url.Parse(item.URL)
	u.RawQuery = ""
	u.ForceQuery = false
	title := item.Title
	if title == "" {
		title = u.Hostname()
	}
	icon := item.Favicon
	if icon != "" {
		v, _ := url.Parse(icon)
		v.RawQuery = ""
		v.ForceQuery = false
		icon = v.String()
	}
	o.emit("evidence.upserted", map[string]any{
		"source_id": item.SourceID, "url": u.String(), "title": title, "favicon": icon,
		"published_date": item.PublishedDate, "checked_at": item.CheckedAt,
		"action": string(item.Source), "evidence_kind": kind,
	})
}

func (o *progress) finish(parent, ctx context.Context, c Config, out *Report, failure error) error {
	sort.SliceStable(out.Results, func(i, j int) bool {
		a, b := out.Results[i], out.Results[j]
		if c.Rank != nil {
			return c.Rank(a) > c.Rank(b)
		}
		return a.Score > b.Score
	})
	boundContent(out.Results, c.MaxEvidenceChars, 3000)
	var err error
	if ctx.Err() != nil {
		failure = ctx.Err()
	}
	if parent.Err() != nil {
		err = parent.Err()
		out.StopReason = err.Error()
		out.Status = Unavailable
	} else if failure != nil {
		if reason(failure) != "provider_error" || out.StopReason != "request_limit" || len(out.Results) == 0 {
			out.StopReason = reason(failure)
		}
		if len(out.Results) > 0 {
			out.Status = Partial
		} else {
			out.Status = Unavailable
		}
		if c.StrictErrors && (out.Status == Unavailable || errors.Is(failure, context.DeadlineExceeded)) {
			err = failure
		}
	} else if len(out.Results) == 0 {
		out.Status = Empty
	} else {
		out.Status = Success
	}
	kind := "completed"
	if err != nil {
		kind = "failed"
	}
	out.Stats.DurationMS = time.Since(o.start).Milliseconds()
	o.emit(kind, map[string]any{"results": len(out.Results), "links": len(out.Links), "calls": len(out.Queries), "stop_reason": out.StopReason, "status": string(out.Status), "stats": out.Stats})

	return err
}
