// Example 20 keeps one agent and its scheduler alive across chat turns.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	zhizhi "github.com/cocoyes/zhizhi-agent-runtime"
	"github.com/cocoyes/zhizhi-agent-runtime/adapter/model/openaicompat"
	"github.com/cocoyes/zhizhi-agent-runtime/adapter/search/tavily"
	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/observe"
	"github.com/cocoyes/zhizhi-agent-runtime/schedule"
	"github.com/cocoyes/zhizhi-agent-runtime/search"
)

const (
	userID    = "local-user"
	sessionID = "task-chat"
)

func main() {
	preset := flag.Bool("preset", false, "create a daily English practice task before the first turn")
	flag.Parse()
	if err := run(*preset); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(preset bool) error {
	if os.Getenv("LLM_BASE_URL") == "" || os.Getenv("LLM_MODEL") == "" {
		return fmt.Errorf("set LLM_BASE_URL and LLM_MODEL, and LLM_API_KEY if required")
	}
	client := openaicompat.New(openaicompat.Config{
		BaseURL: os.Getenv("LLM_BASE_URL"),
		APIKey:  os.Getenv("LLM_API_KEY"),
		Model:   os.Getenv("LLM_MODEL"),
	})
	// WithSchedule registers the management tools and starts the scheduler once.
	options := []zhizhi.Option{
		zhizhi.WithModel(client),
		zhizhi.WithSystemPrompt(`Answer in the user's language. Chat normally unless the user asks for an action.
Use task_list to resolve existing tasks by name or conversation context. Ask if the match is ambiguous.
Use task_run to run an existing task now without creating a duplicate. Check task_history for actual results.
Only report a schedule change after the corresponding tool succeeds.`),
		zhizhi.WithSchedule(schedule.Config{
			Timezone: "Asia/Shanghai",
			OnResult: func(r schedule.Run) {
				text := r.Output
				if r.Error != "" {
					text = r.Error
				}
				fmt.Printf("\n[Task %s | %s] %s\n", r.Snapshot.Name, r.Status, text)
			},
			OnError: func(err error) { fmt.Fprintln(os.Stderr, "Scheduler error:", err) },
		}),
	}
	if key := strings.TrimSpace(os.Getenv("TAVILY_API_KEY")); key != "" {
		options = append(options, zhizhi.WithSearch(search.Config{
			Provider: tavily.New(tavily.Config{APIKey: key}),
			Mode:     search.Auto,
			Observer: observe.Func(func(e observe.Event) {
				if e.Type == "search.query.started" {
					fmt.Printf("\n[smart_search] %s\n", e.Data["query"])
				}
			}),
		}))
	} else {
		fmt.Println("Web search is disabled. Set TAVILY_API_KEY to enable it.")
	}
	agent, err := zhizhi.New(options...)
	if err != nil {
		return err
	}
	defer agent.Close(context.Background())

	if preset {
		s, _ := zhizhi.SchedulerOf(agent)
		task, err := s.Create(context.Background(), schedule.Context{
			UserID: userID, SessionID: sessionID, Input: "Give me an English exercise every day at 9 AM.",
		}, schedule.Definition{
			Name: "Daily English", Instruction: "Write one English fill-in-the-blank exercise with an answer and a brief explanation in English.",
			Schedule: &schedule.Rule{Type: "daily", Time: "09:00"},
		})
		if err != nil {
			return err
		}
		fmt.Printf("Preset task created. Try 'Run %s now.'\n", task.Name)
	}

	var history []model.Message
	input := bufio.NewScanner(os.Stdin)
	fmt.Println("Chat or schedule a task. Use /clear to clear the conversation or /exit to stop the scheduler and quit.")
	for {
		fmt.Print("You > ")
		if !input.Scan() {
			return input.Err()
		}
		text := strings.TrimSpace(input.Text())
		switch text {
		case "":
			continue
		case "/exit":
			return nil
		case "/clear":
			history = nil
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		resp, err := agent.Run(ctx, zhizhi.Request{
			UserID: userID, SessionID: sessionID, Messages: history, Input: text,
		}, zhizhi.WithRunToolChoice(model.ToolChoiceAuto))
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Request failed:", err)
			continue
		}
		for _, ev := range resp.Evidence {
			fmt.Printf("[Tool] %s\n", ev.ToolID)
		}
		fmt.Println("AI >", resp.Text)
		history = append(history, model.TextMessage(model.RoleUser, text), model.AssistantMessage(resp.Text))
		if len(history) > 20 {
			history = history[2:]
		}
	}
}
