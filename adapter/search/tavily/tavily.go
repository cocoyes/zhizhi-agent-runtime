// Package tavily implements web search, extraction and site traversal.
package tavily

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cocoyes/zhizhi-agent-runtime/search"
)

type Config struct {
	APIKey string
	// Endpoint is the exact search endpoint. Other operations use sibling
	// paths when it ends in /search, or append their name otherwise.
	Endpoint string
	Client   *http.Client
}

type Provider struct{ config Config }

func New(c Config) *Provider {
	if c.Endpoint == "" {
		c.Endpoint = "https://api.tavily.com/search"
	}
	if c.Client == nil {
		c.Client = http.DefaultClient
	}
	return &Provider{c}
}

func (p *Provider) Search(ctx context.Context, q search.Query) ([]search.Result, error) {
	body := map[string]any{"query": q.Query, "include_favicon": true, "max_results": min(20, max(q.MaxResults, 1))}
	if q.Advanced {
		body["search_depth"] = "advanced"
	}
	if q.Topic == "news" {
		body["topic"] = "news"
	} else if q.Country != "" {
		body["country"] = strings.ToLower(q.Country)
	}
	if q.Language != "" {
		body["language"] = q.Language
	}
	switch q.TimeRange {
	case "day", "week", "month", "year":
		body["time_range"] = q.TimeRange
	}
	var out struct {
		Results []search.Result `json:"results"`
	}
	if err := p.post(ctx, "search", body, &out); err != nil {
		return nil, err
	}
	return out.Results, nil
}

func (p *Provider) post(ctx context.Context, operation string, body, out any) error {
	if p.config.APIKey == "" {
		return errors.New("tavily: API key required")
	}
	endpoint := p.config.Endpoint
	if operation != "search" {
		u, err := url.Parse(endpoint)
		if err != nil {
			return errors.New("tavily: invalid endpoint")
		}
		u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), "/search")
		endpoint = u.JoinPath(operation).String()
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+p.config.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.config.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		problem := &search.ProviderError{StatusCode: resp.StatusCode}
		retry := strings.TrimSpace(resp.Header.Get("Retry-After"))
		if n, err := strconv.ParseUint(retry, 10, 32); err == nil {
			problem.RetryAt = time.Now().Add(time.Duration(n) * time.Second)
		} else if t, err := http.ParseTime(retry); err == nil {
			problem.RetryAt = t
		}
		return problem
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}
