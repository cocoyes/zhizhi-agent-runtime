package search

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Per invocation. Only request URLs and observed results can become targets.
// Never turn links embedded in arbitrary page content into provider calls.
type research struct {
	seeds []string
	known map[string]bool
	seen  map[string]bool
	index map[string]int
}

// Share space across sources, carrying unused space from short entries forward.
func boundContent(results []Result, budget, perSource int) {
	for i := range results {
		limit := min(perSource, budget/(len(results)-i))
		results[i].Content = truncate(results[i].Content, limit)
		budget -= utf8.RuneCountInString(results[i].Content)
	}
}

var webLink = regexp.MustCompile(`(?i)https?://[^\s<>"'，。！？；、（）【】]+`)

func newResearch(in Request) *research {
	s := &research{known: map[string]bool{}, seen: map[string]bool{}, index: map[string]int{}}
	add := func(raw string) {
		if u := cleanURL(raw); u != "" && !s.known[u] {
			s.known[u] = true
			s.seeds = append(s.seeds, u)
		}
	}
	for _, raw := range in.URLs {
		add(raw)
	}
	for _, raw := range webLink.FindAllString(in.Query+" "+in.Focus, -1) {
		add(strings.TrimRight(raw, ".,;!?)]:"))
	}
	return s
}

// This is a syntactic filter. Providers that fetch URLs themselves must also
// enforce their network policy at DNS resolution and on redirects.
func cleanURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
			return ""
		}
	} else if !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.ContainsAny(host, ":%") ||
		(host[len(host)-1] >= '0' && host[len(host)-1] <= '9') {
		return ""
	}
	u.Host = strings.ToLower(u.Host)
	if u.EscapedPath() == "/" {
		u.Path = ""
	}
	u.Fragment = ""
	return u.String()
}

func sameHost(a, b string) bool {
	x, _ := url.Parse(a)
	y, _ := url.Parse(b)
	return x.Hostname() == y.Hostname()
}

// prepare owns all limits and validates the whole batch against the prior
// round. A planner cannot raise limits, enable a capability or invent a target.
func (e *Engine) prepare(ctx context.Context, s *research, batch []Query, in Request, limit int) ([]Query, bool, bool) {
	var calls []Query
	rejected, denied := false, false
	for _, q := range batch {
		if q.Action == "" {
			q.Action = ActionSearch
		}
		if !e.Supports(q.Action) {
			rejected = true
			continue
		}
		q.Query = strings.TrimSpace(q.Query)
		q.MaxResults = e.c.MaxResults
		q.Advanced = e.c.Mode == Deep
		if q.Action == ActionSearch && q.TimeRange == "" {
			q.TimeRange = in.TimeRange
		}
		if q.Action == ActionSearch {
			q.URL, q.URLs = "", nil
		}
		if q.Action == ActionExtract && q.URL != "" {
			q.URLs = append(slices.Clone(q.URLs), q.URL)
			q.URL = ""
		}
		if e.c.Policy != nil {
			payload, err := e.c.Policy(ctx, Outbound{Query: q})
			if err != nil || payload.Query.Action != q.Action {
				denied = true
				continue
			}
			q = payload.Query
			q.MaxResults = e.c.MaxResults
			q.Advanced = e.c.Mode == Deep
		}
		switch q.Action {
		case ActionSearch:
			q.URL, q.URLs = "", nil
			if strings.TrimSpace(q.Query) == "" {
				continue
			}
		case ActionExtract:
			if q.URL != "" {
				q.URLs = append(q.URLs, q.URL)
			}
			var targets []string
			for _, raw := range q.URLs {
				u := cleanURL(raw)
				if !s.known[u] {
					rejected = true
					continue
				}
				if !slices.Contains(targets, u) {
					targets = append(targets, u)
				}
				if len(targets) == q.MaxResults {
					break
				}
			}
			if len(targets) == 0 {
				continue
			}
			q.URLs, q.URL = targets, ""
		case ActionCrawl, ActionMap:
			q.URL, q.URLs = cleanURL(q.URL), nil
			if !s.known[q.URL] {
				rejected = true
				continue
			}
		}
		key := requestKey(q)
		if s.seen[key] {
			continue
		}
		s.seen[key] = true
		calls = append(calls, q)
		if len(calls) == limit {
			break
		}
	}
	return calls, rejected, denied
}

// Only the preview follows completion order. Planner state and report stay deterministic.
func (s *research) preview(out *Report) func(Query, response, func(Result)) {
	p := research{known: maps.Clone(s.known), index: maps.Clone(s.index)}
	view := Report{Results: slices.Clone(out.Results)}
	return func(q Query, r response, notify func(Result)) {
		if q.Action == ActionMap {
			return
		}
		for _, item := range r.items[:min(len(r.items), q.MaxResults)] {
			if p.merge(&view, q, response{items: []Result{item}, checked: r.checked}) > 0 {
				notify(view.Results[p.index[cleanURL(item.URL)]])
			}
		}
	}
}

func (s *research) merge(out *Report, q Query, r response) int {
	count := 0
	for _, raw := range r.links[:min(len(r.links), q.MaxResults)] {
		u := cleanURL(raw)
		if u != "" && sameHost(q.URL, u) && !s.known[u] {
			s.known[u] = true
			out.Links = append(out.Links, u)
			count++
		}
	}
	for _, item := range r.items[:min(len(r.items), q.MaxResults)] {
		u := cleanURL(item.URL)
		if u == "" || q.Action == ActionCrawl && !sameHost(q.URL, u) ||
			q.Action == ActionExtract && !slices.Contains(q.URLs, u) {
			continue
		}
		if q.Action != ActionSearch && strings.TrimSpace(item.Content) == "" {
			continue
		}
		item.URL, item.Source = u, q.Action
		item.SourceID = fmt.Sprintf("%x", sha256.Sum256([]byte(u)))[:24]
		item.CheckedAt = r.checked.Format("2006-01-02T15:04:05.999999999Z07:00")
		item.Content = truncate(item.Content, 3000)
		item.Title = truncate(strings.TrimSpace(item.Title), 300)
		item.Favicon = cleanURL(item.Favicon)
		if i, ok := s.index[u]; ok {
			// Upgrade snippets in place without discarding ranking or metadata.
			old := &out.Results[i]
			old.Score = max(old.Score, item.Score)
			enriched := old.Title == "" && item.Title != "" || old.Favicon == "" && item.Favicon != ""
			if old.Favicon == "" {
				old.Favicon = item.Favicon
			}
			if old.Title == "" {
				old.Title = item.Title
			}
			if old.PublishedDate == "" {
				old.PublishedDate = item.PublishedDate
			}
			if q.Action == ActionSearch || old.Source == ActionExtract || old.Source == q.Action {
				// Late metadata can complete a card without downgrading a page to a snippet.
				if enriched {
					count++
				}
				continue
			}
			old.Content, old.Source, old.CheckedAt = item.Content, item.Source, item.CheckedAt
		} else {
			s.known[u] = true
			s.index[u] = len(out.Results)
			out.Results = append(out.Results, item)
		}
		count++
	}
	return count
}
