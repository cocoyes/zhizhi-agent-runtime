package tavily

import (
	"context"
	"errors"
	"fmt"

	"github.com/cocoyes/zhizhi-agent-runtime/search"
)

func (p *Provider) Extract(ctx context.Context, req search.ExtractRequest) ([]search.Result, error) {
	if len(req.URLs) < 1 || len(req.URLs) > 20 {
		return nil, errors.New("tavily: extract requires 1 to 20 URLs")
	}
	body := map[string]any{"urls": req.URLs, "include_published_date": true}
	if req.Query != "" {
		body["query"] = req.Query
	}
	return p.pages(ctx, "extract", body, req.Advanced)
}

func siteBody(req search.SiteRequest) map[string]any {
	limit := max(1, req.Limit)
	body := map[string]any{
		"url": req.URL, "limit": limit, "allow_external": false,
		"max_depth": min(5, max(1, req.MaxDepth)), "max_breadth": min(500, limit),
	}
	if req.Instructions != "" {
		body["instructions"] = req.Instructions
	}
	return body
}

func (p *Provider) Map(ctx context.Context, req search.SiteRequest) ([]string, error) {
	var out struct {
		Results []string `json:"results"`
	}
	if err := p.post(ctx, "map", siteBody(req), &out); err != nil {
		return nil, err
	}
	return out.Results, nil
}

func (p *Provider) Crawl(ctx context.Context, req search.SiteRequest) ([]search.Result, error) {
	return p.pages(ctx, "crawl", siteBody(req), req.Advanced)
}

func (p *Provider) pages(ctx context.Context, operation string, body map[string]any, advanced bool) ([]search.Result, error) {
	body["include_favicon"] = true
	if advanced {
		body["extract_depth"] = "advanced"
	}
	var out struct {
		Results []struct {
			search.Result
			RawContent string `json:"raw_content"`
		} `json:"results"`
		Failed []struct{} `json:"failed_results"`
	}
	if err := p.post(ctx, operation, body, &out); err != nil {
		return nil, err
	}
	results := make([]search.Result, 0, len(out.Results))
	for _, page := range out.Results {
		if page.RawContent != "" {
			page.Content = page.RawContent
		}
		results = append(results, page.Result)
	}
	if len(out.Failed) > 0 {
		return results, fmt.Errorf("tavily: failed to retrieve %d page(s)", len(out.Failed))
	}
	return results, nil
}
