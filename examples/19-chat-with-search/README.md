# Chat with optional web search

Run the example from the repository root with a model that supports tool calling. Set the environment variables in your shell.

```powershell
$env:LLM_BASE_URL = "https://your-provider.example/v1"
$env:LLM_MODEL = "your-model"
$env:LLM_API_KEY = "your-model-key"
$env:TAVILY_API_KEY = "your-tavily-key"

go run ./examples/19-chat-with-search
```

`WithSearch` registers `smart_search`. With `ToolChoiceAuto`, the model decides whether to search on each turn. Once it calls the tool, `search.Auto` handles query planning and follow-up searches.

Try these messages in order and watch when the model chooses to search.

1. Write a short text inviting a friend to a music festival.
2. Find music festivals in Shanghai next month and link to the organizers.
3. Put those results in a table.

The terminal prints each query sent to Tavily with a `[smart_search]` prefix. The model receives the last 10 turns of conversation. Use `/clear` to clear the conversation or `/exit` to quit. Model and search providers may charge for usage.
