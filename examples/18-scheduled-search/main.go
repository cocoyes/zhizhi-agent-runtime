// Example 18 runs the same daily briefing twice to demonstrate task memory.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	zhizhi "github.com/cocoyes/zhizhi-agent-runtime"
	"github.com/cocoyes/zhizhi-agent-runtime/adapter/search/tavily"
	"github.com/cocoyes/zhizhi-agent-runtime/examples/internal/demo"
	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/observe"
	"github.com/cocoyes/zhizhi-agent-runtime/schedule"
	"github.com/cocoyes/zhizhi-agent-runtime/search"
)

func main() {
	demo.Main(run)
}

func run(ctx context.Context, m model.Model) error {
	key := os.Getenv("TAVILY_API_KEY")
	if key == "" {
		return fmt.Errorf("set TAVILY_API_KEY to enable Tavily search")
	}
	provider := tavily.New(tavily.Config{APIKey: key})
	topic := strings.TrimSpace(strings.Join(os.Args[1:], " "))
	if topic == "" {
		topic = "Go releases and security announcements"
	}
	var searches, sources atomic.Int64
	results := make(chan schedule.Run, 2)
	agent, err := zhizhi.New(
		zhizhi.WithModel(m),
		zhizhi.WithSearch(search.Config{Provider: provider, Mode: search.Auto,
			Observer: observe.Func(func(e observe.Event) {
				switch e.Type {
				case "search.query.started":
					fmt.Println("Query:", e.Data["query"])
				case "search.completed":
					searches.Add(1)
					count, _ := e.Data["results"].(int)
					sources.Add(int64(count))
				}
			}),
		}),
		zhizhi.WithSchedule(schedule.Config{
			DefaultInterval: 24 * time.Hour,
			OnResult: func(r schedule.Run) {
				select {
				case results <- r:
				case <-ctx.Done():
				}
			},
			OnError: func(err error) { fmt.Println("Scheduler error:", err) },
		}),
	)
	if err != nil {
		return err
	}
	defer agent.Close(context.Background())

	s, _ := zhizhi.SchedulerOf(agent)
	const user = "demo-user"
	task, err := s.Create(ctx, schedule.Context{
		UserID: user, SessionID: "go-news",
		Input:    "Every 24 hours send a briefing without repeating stories. Topic: " + topic,
		Metadata: map[string]any{"city": "Shanghai", "country": "CN", "timezone": "Asia/Shanghai"},
	}, schedule.Definition{
		Name: "Daily briefing",
		Instruction: `Read task memory first. Use smart_search to find recent news about the topic below. Prefer primary sources.
Summarize only new stories with source URLs. Skip URLs already in the "seen" array.
Save the latest 20 reported URLs under "seen" for the next run. If nothing changed, report that briefly.
Topic: ` + topic,
	})
	if err != nil {
		return err
	}
	fmt.Println("Next automatic run:", task.NextRunAt.Format(time.RFC3339))

	// RunNow preserves the automatic schedule. Wait for the first commit before
	// starting the second run so its memory snapshot includes the previous URLs.
	for i := 1; i <= 2; i++ {
		searches.Store(0)
		sources.Store(0)
		if _, err := s.RunNow(ctx, user, task.ID); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case r := <-results:
			if r.Status != schedule.Succeeded {
				return fmt.Errorf("run %s: %s", r.Status, r.Error)
			}
			if searches.Load() == 0 {
				return fmt.Errorf("run %s completed without a successful smart_search", r.ID)
			}
			if sources.Load() == 0 {
				return fmt.Errorf("run %s had no usable search sources", r.ID)
			}
			saved, err := s.Get(ctx, user, task.ID)
			if err != nil {
				return err
			}
			if _, ok := saved.Memory["seen"]; !ok {
				return fmt.Errorf("run %s did not save the seen URLs", r.ID)
			}
			fmt.Printf("Briefing %d: %s\n  Seen: %v\n", i, r.Output, saved.Memory["seen"])
		}
	}
	return nil
}
