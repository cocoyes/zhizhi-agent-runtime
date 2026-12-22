// Example 16 shows how an agent selects smart_search and refines a local query.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	zhizhi "github.com/cocoyes/zhizhi-agent-runtime"
	"github.com/cocoyes/zhizhi-agent-runtime/adapter/search/tavily"
	"github.com/cocoyes/zhizhi-agent-runtime/examples/internal/demo"
	"github.com/cocoyes/zhizhi-agent-runtime/model"
	"github.com/cocoyes/zhizhi-agent-runtime/observe"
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
	invocation := 0
	agent, err := zhizhi.New(
		zhizhi.WithModel(m),
		zhizhi.WithSearch(search.Config{
			Provider: provider, Mode: search.Auto, MaxParallel: 2,
			Observer: observe.Func(func(e observe.Event) {
				switch e.Type {
				case "search.started":
					invocation++
					fmt.Printf("Search %d\n", invocation)
				case "search.planned":
					fmt.Printf("Round %v\n", e.Data["round"])
				case "search.query.started":
					fmt.Printf("  %s\n", e.Data["query"])
				case "search.completed":
					fmt.Printf("Unique sources: %v\n", e.Data["results"])
				}
			}),
		}),
	)
	if err != nil {
		return err
	}
	defer agent.Close(context.Background())

	question := strings.TrimSpace(strings.Join(os.Args[1:], " "))
	if question == "" {
		question = "What performances does BTS have coming up for the rest of this year?"
	}
	resp, err := agent.Run(ctx, zhizhi.Request{
		Input:    question,
		Metadata: map[string]any{"country": "CN", "city": "Shanghai", "language": "en", "timezone": "Asia/Shanghai"},
	})
	if err != nil {
		return err
	}
	// Show the actual tool evidence independently of the generated summary.
	sources := map[string]bool{}
	callNumber := 0
	for _, ev := range resp.Evidence {
		if ev.ToolID != "smart_search" {
			continue
		}
		callNumber++
		report, ok := ev.Data.(search.Report)
		if !ok {
			return fmt.Errorf("unexpected search evidence type %T", ev.Data)
		}
		for _, warning := range report.Warnings {
			fmt.Printf("Search %d warning: %s\n", callNumber, warning)
		}
		for _, item := range report.Results {
			if !sources[item.URL] {
				fmt.Println(item.Title, item.URL)
				sources[item.URL] = true
			}
		}
	}
	if callNumber == 0 {
		return fmt.Errorf("the model did not call smart_search")
	}
	if len(sources) == 0 {
		return fmt.Errorf("Tavily returned no usable sources")
	}
	fmt.Println(resp.Text)
	return nil
}
