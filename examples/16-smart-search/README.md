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

Without an argument the example asks about upcoming BTS performances this year. The sample location is Shanghai. Change the request metadata to supply your own location. The model decides which searches to issue and whether a second round would help. Each Search number identifies a separate tool call. Round numbers restart inside each call. If planning fails, the warning identifies the affected round and fallback. The program prints the queries, URLs returned by Tavily and the model's answer. If no search occurred or no usable sources were returned, the program reports an error.

Queries go to Tavily and evidence goes to your model provider. Both services may charge for usage.
