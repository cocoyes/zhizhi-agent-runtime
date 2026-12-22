// Example 19 is a multi-turn chat. Each turn may use smart_search or answer directly.
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	zhizhi "github.com/cocoyes/zhizhi-agent-runtime"
	"github.com/cocoyes/zhizhi-agent-runtime/adapter/model/openaicompat"
	"github.com/cocoyes/zhizhi-agent-runtime/adapter/search/tavily"
	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/observe"
	"github.com/cocoyes/zhizhi-agent-runtime/search"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	for _, key := range []string{"LLM_BASE_URL", "LLM_MODEL", "TAVILY_API_KEY"} {
		if os.Getenv(key) == "" {
			return fmt.Errorf("set %s before starting chat", key)
		}
	}
	client := openaicompat.New(openaicompat.Config{
		BaseURL: os.Getenv("LLM_BASE_URL"),
		APIKey:  os.Getenv("LLM_API_KEY"),
		Model:   os.Getenv("LLM_MODEL"),
	})
	agent, err := zhizhi.New(
		zhizhi.WithModel(client),
		zhizhi.WithSystemPrompt("You are a helpful conversational assistant. Answer in the user's language."),
		zhizhi.WithSearch(search.Config{
			Provider: tavily.New(tavily.Config{APIKey: os.Getenv("TAVILY_API_KEY")}),
			Mode:     search.Auto,
			Observer: observe.Func(func(e observe.Event) {
				if e.Type == "search.query.started" {
					fmt.Printf("[smart_search] %s\n", e.Data["query"])
				}
			}),
		}),
	)
	if err != nil {
		return err
	}
	defer agent.Close(context.Background())

	const maxTurns = 10
	var history []model.Message
	input := bufio.NewScanner(os.Stdin)
	fmt.Println("Type a message to chat. Use /clear to clear the conversation or /exit to quit.")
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
		// Auto lets the model decide whether to call a tool on this turn.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		resp, err := agent.Run(ctx, zhizhi.Request{
			Input: text, Messages: history,
			UserID: "local-user", SessionID: "terminal-chat",
		}, zhizhi.WithRunToolChoice(model.ToolChoiceAuto))
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Request failed:", err)
			continue
		}
		fmt.Println("AI >", resp.Text)
		// Pass only the visible conversation to the next turn.
		history = append(history, model.TextMessage(model.RoleUser, text), model.AssistantMessage(resp.Text))
		if len(history) > 2*maxTurns {
			history = history[2:]
		}
	}
}
