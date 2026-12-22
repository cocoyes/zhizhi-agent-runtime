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
	"github.com/cocoyes/zhizhi-agent-runtime/schedule"
	"github.com/cocoyes/zhizhi-agent-runtime/search"
)

type taskModel struct {
	scriptedModel
	t         *testing.T
	reference string
}

func (m *taskModel) Generate(ctx context.Context, in model.ModelInput) (*model.ModelOutput, error) {
	m.calls++
	if len(in.Messages) == 0 || in.Messages[0].Role != model.RoleSystem {
		m.t.Error("missing time context")
		return &model.ModelOutput{}, nil
	}
	prompt := in.Messages[0].Content
	const prefix = "Current date and time: "
	_, tail, ok := strings.Cut(prompt, prefix)
	stamp, _, _ := strings.Cut(tail, ".")
	if !ok || strings.Count(prompt, prefix) != 1 {
		m.t.Errorf("expected one current time in call %d", m.calls)
	}
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return nil, err
	}
	ref, err := time.ParseInLocation(time.DateTime, stamp, loc)
	if err != nil || time.Since(ref).Abs() > time.Minute {
		m.t.Errorf("invalid time reference %q", stamp)
	}
	if m.calls == 1 || m.calls == 3 {
		m.reference = stamp
	}
	if m.reference != stamp {
		m.t.Errorf("inconsistent clock within run %d", m.calls)
	}
	catalog := map[string]bool{}
	for _, s := range in.Tools {
		catalog[s.Function.Name] = true
	}
	invoke := func(name, args string) (*model.ModelOutput, error) {
		if !catalog[name] {
			m.t.Errorf("missing %s", name)
		}
		c := toolCall(name, name)
		c.Function.Arguments = args
		return &model.ModelOutput{ToolCalls: []model.ToolCallRequest{c}}, nil
	}
	switch m.calls {
	case 1:
		return invoke("task_create", `{"name":"news","instruction":"Find local releases","schedule":{"type":"daily","time":"09:30"},"max_runs":5,"expires_at":"2099-12-31T16:00:00Z"}`)
	case 2:
		return &model.ModelOutput{Text: "created"}, nil
	case 3:
		if catalog["task_create"] || !catalog["task_memory_get"] || !strings.Contains(in.Messages[len(in.Messages)-1].Content, "Find local releases") {
			m.t.Errorf("invalid task scope")
		}
		return invoke("smart_search", `{"query":"local releases"}`)
	case 4:
		if len(catalog) != 0 || !strings.Contains(in.Messages[1].Content, "Shanghai") {
			m.t.Errorf("missing location or recursive tools")
		}
		return &model.ModelOutput{Text: `{"queries":[{"query":"Shanghai news","topic":"news","country":"china"},{"query":"Shanghai release","country":"china"}]}`}, nil
	case 5:
		if !strings.Contains(in.Messages[1].Content, "example.org") {
			m.t.Error("missing evidence")
		}
		return &model.ModelOutput{Text: `{"queries":[{"query":"Shanghai release details"}]}`}, nil
	case 6:
		if !strings.Contains(in.Messages[len(in.Messages)-1].Content, "example.org") {
			m.t.Error("no search report")
		}
		return invoke("task_memory_set", `{"key":"seen","value":"news"}`)
	default:
		return &model.ModelOutput{Text: "report"}, nil
	}
}

func TestScheduledSearch(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q map[string]any
		if json.NewDecoder(r.Body).Decode(&q) != nil || r.Header.Get("Authorization") != "Bearer test" || q["topic"] == "news" && q["country"] != nil {
			t.Error("bad request")
		}
		_, _ = w.Write([]byte(`{"results":[{"url":"https://example.org","title":"release","content":"news"}]}`))
	}))
	defer server.Close()
	eventsDB := schedule.NewMemoryStore()
	results := make(chan schedule.Run, 1)
	m := &taskModel{t: t}
	a, err := New(WithSchedule(schedule.Config{EventStore: eventsDB, OnResult: func(r schedule.Run) { results <- r }, OnError: func(err error) { t.Error(err) }}), WithSearch(search.Config{Provider: tavily.New(tavily.Config{APIKey: "test", Endpoint: server.URL})}), WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	resp, err := a.Run(ctx, Request{UserID: "user", SessionID: "chat", Input: "daily news", Metadata: map[string]any{"city": "Shanghai", "timezone": "Asia/Shanghai"}})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := SchedulerOf(a)
	tasks, err := s.Store().List(ctx, "user", 0, 10)
	if err != nil || len(tasks) != 1 || tasks[0].Input != "daily news" || tasks[0].SessionID != "chat" {
		t.Fatalf("create: %+v %v %+v", tasks, err, resp)
	}
	key := tasks[0].ID
	if tasks[0].MaxRuns != 5 || tasks[0].ExpiresAt == nil {
		t.Fatal("creation tool lost the scheduled limits")
	}
	if _, err = s.RunNow(ctx, "other", key); err != schedule.ErrNotFound {
		t.Fatal("ownership")
	}
	if _, err = s.RunNow(ctx, "user", key); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-results:
		task, _ := s.Get(ctx, "user", key)
		if s.EventStore() != eventsDB {
			t.Fatal("event store override ignored")
		}
		events, _ := s.EventStore().Events(ctx, r.ID, 0, 100)
		if r.Status != schedule.Succeeded || task.ScheduledRunCount != 0 || task.RunCount != 1 || task.Memory["seen"] != "news" || len(events) < 10 || r.Output != "report" || m.calls != 7 {
			t.Fatalf("run: %+v events: %+v", r, events)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout")
	}
}
