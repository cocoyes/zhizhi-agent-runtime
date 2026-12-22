# Daily briefing with Tavily and task memory

Configure the [model and Tavily credentials](../16-smart-search/README.md). Supply a topic or use the default topic of Go releases and security announcements.

```sh
go run ./examples/18-scheduled-search "Recent changes to the Go standard library"
```

The host creates a 24-hour task through `Scheduler.Create` and triggers two real executions with `RunNow`. Each execution can make several model and Tavily requests and may incur charges. The program waits for the first result to be committed before requesting the second briefing.

The model is instructed to read task memory, search the web, cite new sources and save the latest 20 reported URLs under `seen`. The example prints actual queries, answers and saved memory. New results can appear between executions. The example reports missing search evidence or a missing memory key. The process exits after the two runs, so the in-memory schedule does not remain active.
