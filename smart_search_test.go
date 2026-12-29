package zhizhi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocoyes/zhizhi-agent-runtime/adapter/search/tavily"
	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/search"
)

type researchModel struct {
	scriptedModel
	t *testing.T
}

func (m *researchModel) Generate(_ context.Context, in model.ModelInput) (*model.ModelOutput, error) {
	m.calls++
	last := in.Messages[len(in.Messages)-1].Content
	switch m.calls {
	case 1:
		c := toolCall("research", "smart_search")
		c.Function.Arguments = `{"query":"Verify the upgrade guide","urls":["https://docs.example.org"]}`
		return &model.ModelOutput{ToolCalls: []model.ToolCallRequest{c}}, nil
	case 2:
		if !strings.Contains(last, "docs.example.org") || !strings.Contains(in.Messages[0].Content, `"action":"map"`) {
			m.t.Error("missing seed or provider capabilities")
		}
		return &model.ModelOutput{Text: `{"queries":[{"query":"release"},{"action":"map","url":"https://docs.example.org","query":"upgrade"}]}`}, nil
	case 3:
		if !strings.Contains(in.Messages[0].Content, "No page content has been retrieved yet") {
			m.t.Error("search snippets and mapped links should trigger page verification guidance")
		}
		if !strings.Contains(last, `"links":["https://docs.example.org/guide"]`) || !strings.Contains(last, "snippet") || strings.Contains(last, "outside.example.org") {
			m.t.Errorf("unexpected planner feedback: %s", last)
		}
		return &model.ModelOutput{Text: `{"queries":[
			{"action":"crawl","url":"https://invented.example.org"},
			{"action":"extract","urls":["https://docs.example.org/release","https://docs.example.org/guide","https://docs.example.org/guide#top"]},
			{"action":"crawl","url":"https://docs.example.org/guide","query":"migration"},
			{"query":"over budget"}]}`}, nil
	default:
		if !strings.Contains(last, "verified details") || !strings.Contains(last, "migration steps") {
			m.t.Errorf("missing final evidence: %s", last)
		}
		return &model.ModelOutput{Text: "done"}, nil
	}
}

func TestSmartSearchResearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test" || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid Tavily request")
		}
		if r.URL.Path == "/v1/map" || r.URL.Path == "/v1/crawl" {
			if body["allow_external"] != false || body["limit"] != 5.0 || body["max_depth"] != 2.0 {
				t.Errorf("unbounded site request: %v", body)
			}
		}
		switch r.URL.Path {
		case "/v1/search":
			if body["query"] != "release" {
				t.Errorf("unexpected search %v", body)
			}
			_, _ = w.Write([]byte(`{"results":[{"url":"https://docs.example.org/release#v2","title":"Release","content":"snippet","score":0.9}]}`))
		case "/v1/map":
			_, _ = w.Write([]byte(`{"results":["https://docs.example.org/guide","https://outside.example.org"]}`))
		case "/v1/extract":
			urls, _ := body["urls"].([]any)
			if len(urls) != 2 || body["extract_depth"] != "advanced" {
				t.Errorf("unexpected extraction: %v", body)
			}
			_, _ = w.Write([]byte(`{"results":[{"url":"https://docs.example.org/release","raw_content":"verified details"}],"failed_results":[{"url":"https://docs.example.org/guide","error":"provider text"}]}`))
		case "/v1/crawl":
			if body["url"] != "https://docs.example.org/guide" || body["instructions"] != "migration" {
				t.Errorf("unexpected crawl: %v", body)
			}
			_, _ = w.Write([]byte(`{"results":[{"url":"https://docs.example.org/steps","raw_content":"migration steps"}]}`))
		default:
			t.Errorf("unexpected endpoint %v", r.URL)
		}
	}))
	defer server.Close()
	provider := tavily.New(tavily.Config{APIKey: "test", Endpoint: server.URL + "/v1/search"})
	a, err := New(WithModel(&researchModel{t: t}), WithSearch(search.Config{Mode: search.Deep, Provider: provider, MaxQueries: 4}))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	resp, err := a.Run(t.Context(), Request{Input: "Verify the upgrade guide"})
	if err != nil || len(resp.Evidence) != 1 {
		t.Fatalf("missing search report: %v, %v", err, resp)
	}
	report := resp.Evidence[0].Data.(search.Report)
	if len(report.Results) != 2 || report.Results[0].Score != 0.9 || report.Results[0].Title != "Release" ||
		report.Results[0].Source != search.ActionExtract || report.Results[1].Source != search.ActionCrawl ||
		len(report.Warnings) != 2 || strings.Contains(strings.Join(report.Warnings, ""), "provider text") || report.StopReason != "request_limit" {
		t.Fatalf("unexpected report: %+v", report)
	}
}
