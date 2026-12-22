# Create a recurring task from natural language

Set `LLM_BASE_URL`, `LLM_MODEL` and, if required, `LLM_API_KEY` for a tool-calling OpenAI-compatible model. For web searches, also set `TAVILY_API_KEY`. This registers `smart_search` on the agent that creates and executes tasks. The model decides when to search. Each query appears with a `[smart_search]` prefix and may incur Tavily charges.

```sh
go run ./examples/17-scheduled-task "Every morning at 9, search the web for Go releases from the last 24 hours and summarize them with official links."
```

Without a Tavily key, search is disabled and ordinary reminders still work.

```sh
go run ./examples/17-scheduled-task "Every 15 seconds remind me to look away from the screen, five times in total."
```

Without an argument the example requests a stretch reminder every ten seconds for three runs. The model creates one recurring task using `task_create`. The host prints the actual limits before starting the scheduler.

For a bounded task the process waits for the configured count or deadline, whichever comes first. Failed scheduled runs count. Manual previews do not. Press Ctrl+C to stop early. For an unlimited task the host pauses after one result, using an immediate preview if the first trigger is more than a minute away.

Each execution may incur model and search charges. History lives in memory until the process exits. See [task limits and storage requirements](../../docs/search-schedule.md).
