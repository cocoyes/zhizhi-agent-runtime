# Smart search with Tavily

From the repository root, set these environment variables in your shell. The example reads the process environment directly.

| Variable | Value |
| --- | --- |
| `LLM_BASE_URL` | OpenAI-compatible base URL, including the version path if needed. The adapter appends `/chat/completions`. |
| `LLM_MODEL` | Model with tool calling enabled |
| `LLM_API_KEY` | Model credential if required by your endpoint |
| `TAVILY_API_KEY` | Tavily credential |

```sh
go run ./examples/16-smart-search "Find upcoming Go conferences in Europe and verify their dates with the organizers."
```

Without an argument the example asks about entertainment news in China and South Korea. It prints each source title, URL and optional favicon URL as requests finish. An update with the same source ID replaces the previous snippet when a page is read. Each search has its own round numbers and reports its status, provider calls and cache hits. The example shares a request and page budget across the run. Partial reports retain usable evidence.

Queries go to Tavily and evidence goes to your model provider. Both services may charge for usage.