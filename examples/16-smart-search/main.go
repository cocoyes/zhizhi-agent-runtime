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
	agent, err := zhizhi.New(
		zhizhi.WithModel(m),
		zhizhi.WithSearch(search.Config{
			Provider: provider, Mode: search.Deep, MaxParallel: 2,
			Limits: search.Limits{Requests: 12, Parallel: 3, ExtractPages: 12, CrawlPages: 10, AnswerCalls: 1},
			Observer: observe.Func(func(e observe.Event) {
				switch e.Type {
				case "search.started":
					fmt.Printf("Search %v\n", e.Data["search_id"])
				case "search.planned":
					fmt.Printf("Round %v\n", e.Data["round"])
				case "search.evidence.upserted":
					fmt.Printf("  [%v] %v %v %v favicon=%v\n", e.Data["source_id"], e.Data["evidence_kind"], e.Data["title"], e.Data["url"], e.Data["favicon"])
				case "search.completed":
					fmt.Printf("%v: %v sources, stopped: %v, stats: %+v\n", e.Data["status"], e.Data["results"], e.Data["stop_reason"], e.Data["stats"])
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
		question = "帮我看看fantopia最近在卖什么票，哪些还能买的"
		//question = "Could you look up the latest developments in the Chinese and Korean entertainment industries for me?"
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
	hasLinks := false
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
		if report.Status == search.Partial {
			fmt.Printf("Partial search (%s). Check remaining gaps before relying on these sources.\n", report.StopReason)
		}
		for _, warning := range report.Warnings {
			fmt.Printf("Search %d warning: %s\n", callNumber, warning)
		}
		for _, link := range report.Links {
			hasLinks = true
			fmt.Println("Discovered", link)
		}
		pages := 0
		for _, item := range report.Results {
			if item.Source == search.ActionExtract || item.Source == search.ActionCrawl {
				pages++
			}
			if !sources[item.URL] {
				fmt.Printf("[%s] %s %s\n", item.Source, item.Title, item.URL)
				sources[item.URL] = true
			}
		}
		fmt.Printf("Search %d evidence: %d snippets, %d pages read, %d links discovered\n",
			callNumber, len(report.Results)-pages, pages, len(report.Links))
	}
	if callNumber == 0 {
		return fmt.Errorf("the model did not call smart_search")
	}
	if len(sources) == 0 && !hasLinks {
		return fmt.Errorf("Tavily returned no usable sources")
	}
	fmt.Println(resp.Text)
	return nil
}
