// Package tavily implements search.Provider over the Tavily Search API.
package tavily

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cocoyes/zhizhi-agent-runtime/search"
)

type Config struct {
	APIKey, Endpoint string
	Client           *http.Client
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
	if p.config.APIKey == "" {
		return nil, errors.New("tavily: API key required")
	}
	body := map[string]any{"query": q.Query, "max_results": min(20, max(q.MaxResults, 1))}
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
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.config.Endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.config.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.config.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tavily: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Results []search.Result `json:"results"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out)
	return out.Results, err
}
