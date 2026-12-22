# Manage and run tasks in chat

Run the example from the repository root. Set `LLM_BASE_URL`, `LLM_MODEL` and, if required by your provider, `LLM_API_KEY`. Choose a model that supports tool calling. Set `TAVILY_API_KEY` to enable web search in both chat and background tasks.

## Start with an empty task list

```sh
go run ./examples/20-chat-with-tasks
```

Try these messages in order to see how the model uses conversation history and selects tools.

1. Suggest a simple stretch I can do at my desk.
2. Remind me to do that stretch every 30 seconds, three times in total.
3. What tasks do I have?
4. Run that reminder once now.
5. Show me its execution history.

## Start with a preset task

```sh
go run ./examples/20-chat-with-tasks -preset
```

This creates **Daily English** before the first turn. It runs every day at 9 AM Shanghai time. Try “Run Daily English now,” then “Move it to 8 PM every day” or “Pause it.” Manual runs leave the next scheduled time unchanged and do not count toward the scheduled run limit.

## What to expect

- `WithSchedule` registers the task tools and starts the scheduler once. `ToolChoiceAuto` lets the model choose tools on each turn.
- `[Tool]` identifies a tool called during chat. `[Task ...]` shows a background result, which may arrive after the assistant confirms that execution started.
- The example keeps the last 10 turns. `/clear` clears the conversation and keeps your tasks. `/exit` stops the scheduler and discards all in-memory tasks, execution history and task memory.
- Tasks without limits continue running while the program is open. Model and search providers may charge for each call.
