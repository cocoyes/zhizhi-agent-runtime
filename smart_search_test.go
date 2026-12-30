package zhizhi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocoyes/zhizhi-agent-runtime/adapter/search/tavily"
	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/observe"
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
		if strings.Contains(last, "logo.png") {
			m.t.Error("icon leaked to planner")
		}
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

type researchPlanner struct{ model.Model }

func (p researchPlanner) Generate(ctx context.Context, in model.ModelInput) (*model.ModelOutput, error) {
	out, err := p.Model.Generate(ctx, in)
	out.Usage.TotalTokens = 7
	return out, err
}

func TestSmartSearchResearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test" || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid Tavily request")
		}
		if (body["include_favicon"] == true) != (r.URL.Path != "/v1/map") {
			t.Errorf("unexpected favicon flag on %s", r.URL.Path)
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
			_, _ = w.Write([]byte(`{"results":[{"url":"https://docs.example.org/release#v2","title":"Release","favicon":"https://cdn.example.org/logo.png","content":"snippet","score":0.9}]}`))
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
	m := &researchModel{t: t}
	var ids []string
	a, err := New(WithModel(m), WithSearch(search.Config{Model: researchPlanner{m}, Mode: search.Deep, Provider: provider, MaxQueries: 4,
		Observer: observe.Func(func(ev observe.Event) {
			if ev.Type == "search.evidence.upserted" && ev.Data["url"] == "https://docs.example.org/release" {
				if ev.Data["title"] != "Release" || ev.Data["favicon"] != "https://cdn.example.org/logo.png" {
					t.Errorf("incomplete card: %v", ev.Data)
				}
				ids = append(ids, ev.Data["source_id"].(string))
			}
		}),
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	resp, err := a.Run(t.Context(), Request{Input: "Verify the upgrade guide"})
	if err != nil || len(resp.Evidence) != 1 {
		t.Fatalf("missing search report: %v, %v", err, resp)
	}
	report := resp.Evidence[0].Data.(search.Report)
	if resp.Stats.ModelCalls != 4 || resp.Usage.TotalTokens != 14 || len(ids) != 2 || ids[0] == "" || ids[0] != ids[1] || report.Status != search.Partial {
		t.Fatalf("model calls=%d usage=%+v ids=%v status=%s", resp.Stats.ModelCalls, resp.Usage, ids, report.Status)
	}
	if len(report.Results) != 2 || report.Results[0].Favicon != "https://cdn.example.org/logo.png" || report.Results[0].Score != 0.9 || report.Results[0].Title != "Release" ||
		report.Results[0].Source != search.ActionExtract || report.Results[1].Source != search.ActionCrawl ||
		len(report.Warnings) != 2 || strings.Contains(strings.Join(report.Warnings, ""), "provider text") || report.StopReason != "request_limit" {
		t.Fatalf("unexpected report: %+v", report)
	}
}

type searchStreamModel struct{ streamModel }
type searchCallStream struct{ streamStub }

func (s *searchCallStream) Recv(ctx context.Context) (model.StreamEvent, error) {
	ev, err := s.streamStub.Recv(ctx)
	if err == nil {
		ev.ToolCallDeltas[0].Name = "smart_search"
		ev.ToolCallDeltas[0].Arguments = `{"query":"version"}`
	}
	return ev, err
}
func (m *searchStreamModel) Stream(context.Context, model.ModelInput) (model.Stream, error) {
	m.calls++
	if m.calls == 1 {
		return &searchCallStream{}, nil
	}
	return &finalTextStream{}, nil
}
func (m *searchStreamModel) Generate(context.Context, model.ModelInput) (*model.ModelOutput, error) {
	return &model.ModelOutput{Text: `{"queries":[{"query":"fast"},{"query":"slow"}]}`}, nil
}

func TestSearchStreamLiveCard(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q search.Query
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		if q.Query == "slow" {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte(`{"results":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"url":"https://docs.example.org/v?private=1","title":"Version","favicon":"https://cdn.example.org/favicon.ico?private=1","content":"version"}]}`))
	}))
	defer server.Close()
	a, err := New(WithModel(&searchStreamModel{}), WithSearch(search.Config{Provider: tavily.New(tavily.Config{APIKey: "test", Endpoint: server.URL}), MaxRounds: 1}))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := a.Stream(ctx, Request{Input: "version"})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	seen := false
	for {
		ev, err := stream.Recv(ctx)
		if err != nil {
			t.Fatal(err)
		}
		switch ev.Type {
		case EventSearchEvidence:
			if seen || ev.Data["title"] != "Version" || ev.Data["url"] != "https://docs.example.org/v" || ev.Data["favicon"] != "https://cdn.example.org/favicon.ico" || ev.Data["query"] != nil {
				t.Fatalf("bad live card: %+v", ev)
			}
			seen = true
			close(release)
		case EventRunCompleted:
			if !seen || ev.Response.Text != "stream final" {
				t.Fatalf("missing evidence or answer: %+v", ev)
			}
			return
		}
	}
}
