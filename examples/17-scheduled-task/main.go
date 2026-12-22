// Example 17 runs a bounded recurring task to completion.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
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
	demo.Scheduled(run)
}

func run(ctx context.Context, m model.Model) error {
	request := strings.TrimSpace(strings.Join(os.Args[1:], " "))
	if request == "" {
		request = "Create one recurring task that reminds me to stretch every ten seconds, exactly three times. Keep each reminder short."
	}
	results := make(chan schedule.Run, 1)
	s, err := schedule.New(schedule.Config{
		PollInterval:      100 * time.Millisecond,
		MaxConcurrentRuns: 1,
		OnResult: func(r schedule.Run) {
			select {
			case results <- r:
			case <-ctx.Done():
			}
		},
		OnError: func(err error) { fmt.Println("Scheduler error:", err) },
	})
	if err != nil {
		return err
	}
	// The same agent handles task creation and each scheduled execution.
	options := []zhizhi.Option{zhizhi.WithModel(m), zhizhi.WithScheduler(s)}
	if key := strings.TrimSpace(os.Getenv("TAVILY_API_KEY")); key != "" {
		options = append(options, zhizhi.WithSearch(search.Config{
			Provider: tavily.New(tavily.Config{APIKey: key}),
			Mode:     search.Auto,
			Observer: observe.Func(func(e observe.Event) {
				if e.Type == "search.query.started" {
					fmt.Printf("[smart_search] %s\n", e.Data["query"])
				}
			}),
		}))
	} else {
		fmt.Fprintln(os.Stderr, "Web search disabled. Set TAVILY_API_KEY to enable smart_search.")
	}
	agent, err := zhizhi.New(options...)
	if err != nil {
		return err
	}
	defer agent.Close(context.Background())

	// Keep the scheduler stopped until the host has inspected the created task.
	const user = "demo-user"
	resp, err := agent.Run(ctx, zhizhi.Request{
		UserID: user, SessionID: "task-chat",
		Input: request,
	})
	if err != nil {
		return err
	}
	fmt.Println(resp.Text)
	tasks, err := s.Store().List(ctx, user, 0, 2)
	if err != nil {
		return err
	}
	if len(tasks) != 1 || tasks[0].Status != schedule.Active || tasks[0].NextRunAt == nil || tasks[0].Schedule.Type == "once" {
		return fmt.Errorf("expected the model to create one active recurring task")
	}
	task := tasks[0]
	bounded := task.MaxRuns > 0 || task.ExpiresAt != nil
	fmt.Printf("Task: %s\n", task.Name)
	if task.MaxRuns > 0 {
		fmt.Println("Scheduled run limit:", task.MaxRuns)
	}
	if task.ExpiresAt != nil {
		fmt.Println("Deadline:", task.ExpiresAt.Format(time.RFC3339))
	}
	if !task.LimitReached(*task.NextRunAt) {
		fmt.Println("First run:", task.NextRunAt.Format(time.RFC3339))
	}

	if err = s.Start(ctx); err != nil {
		return err
	}
	defer s.Close(context.Background())
	if !bounded && time.Until(*task.NextRunAt) > time.Minute {
		fmt.Println("The first trigger is more than a minute away. Running once now.")
		if _, err := s.RunNow(ctx, user, task.ID); err != nil {
			return err
		}
	}

	// Expiration can close an idle task without producing another result.
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for task.Status == schedule.Active {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if task.ExpiresAt == nil || time.Now().Before(*task.ExpiresAt) {
				continue
			}
		case r := <-results:
			if r.Status == schedule.Suspended {
				return fmt.Errorf("run %s requires approval", r.ID)
			}
			if r.Status == schedule.Succeeded {
				fmt.Println("Task result:", r.Output)
			} else {
				fmt.Printf("Run %s: %s (%s)\n", r.ID, r.Status, r.Error)
			}
			if !bounded {
				task, err = s.Update(ctx, user, task.ID, schedule.Definition{}, schedule.Paused)
				if err != nil {
					return err
				}
				continue
			}
		}
		task, err = s.Get(ctx, user, task.ID)
		if err != nil {
			return err
		}
	}
	history, err := s.Store().History(ctx, task.ID, 0, 10)
	if err != nil {
		return err
	}
	fmt.Printf("Task %s, scheduled runs: %d, recent history entries: %d\n", task.Status, task.ScheduledRunCount, len(history))
	return nil
}
