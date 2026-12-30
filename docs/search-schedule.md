# Smart search and scheduled tasks

Both features are opt-in. Applications keep using `Agent.Run`, `Stream` and their own tools. Choose the model, tools, search provider and storage at initialization. The task creation tool takes a name, instructions for one run, an optional schedule and optional end conditions.

## Getting started

Add this function to your application and supply a model with tool calling and a Tavily API key. Keep the Agent alive until shutdown, then call `agent.Close(ctx)`.

```go
package assistant

import (
    "fmt"
    "time"

    zhizhi "github.com/cocoyes/zhizhi-agent-runtime"
    "github.com/cocoyes/zhizhi-agent-runtime/adapter/search/tavily"
    "github.com/cocoyes/zhizhi-agent-runtime/model"
    "github.com/cocoyes/zhizhi-agent-runtime/schedule"
    "github.com/cocoyes/zhizhi-agent-runtime/search"
    "github.com/cocoyes/zhizhi-agent-runtime/tool"
)

func NewAssistant(m model.Model, key string, store schedule.Store) (zhizhi.Agent, error) {
    return zhizhi.New(
        zhizhi.WithModel(m),
        zhizhi.WithSearch(search.Config{
            Provider: tavily.New(tavily.Config{APIKey: key}),
            Mode: search.Auto,
        }),
        zhizhi.WithSchedule(schedule.Config{
            Store: store, // nil uses process memory
            Timezone: "Asia/Shanghai",
            DefaultInterval: 24 * time.Hour,
            OnEvent: func(e schedule.Event) { fmt.Println(e.RunID, e.Sequence, e.Type) },
            OnResult: func(r schedule.Run) { fmt.Println(r.TaskID, r.Status) },
            OnError: func(err error) { fmt.Println(err) },
        }),
        zhizhi.WithScheduledToolFilter(func(s tool.Spec) bool {
            switch s.ID {
            case "smart_search", "task_memory_get", "task_memory_set":
                return true
            }
            return false
        }),
    )
}
```

```go
resp, err := agent.Run(ctx, zhizhi.Request{
    UserID: "tenant-a/user-42",
    SessionID: "chat-7",
    Input: "Every day at 9 AM, summarize AI news from the past 24 hours in English. Cite sources and avoid duplicates.",
    Metadata: map[string]any{
        "timezone": "Asia/Shanghai", "city": "Shanghai",
        "country": "CN", "language": "zh-CN",
    },
})
```

Supply a globally unique UserID from authenticated identity. Task access is isolated by user. SessionID identifies the originating conversation. Task tools reject requests without a user identity. Use `r.Snapshot.SessionID` and `r.Snapshot.UserID` in callbacks for delivery. The framework leaves application chat history untouched.

## Current time

When search or task tools are enabled, the runtime appends the current local date and time to the system prompt in `YYYY-MM-DD HH:MM:SS` format. Search rounds in a run share this value. Each background trigger gets a fresh timestamp. No manual prompt changes are needed. The configured time zone defaults to UTC. The prompt omits the weekday and zone name.

## Search

`smart_search` returns queries, deduplicated evidence and warnings for the outer model to compose an answer. Location hints come only from `country`, `region`, `city` and `language`. Auto and Deep use English planning prompts that prioritize explicit locations in the request. News queries encode the region in search terms. The Tavily adapter sends a country parameter only for general searches. Fast sends the query and language hint directly and works well for queries already rewritten.

| Mode | Default rounds | Default request cap | Strategy |
| --- | ---: | ---: | --- |
| Auto | 2 | 6 | Run independent operations concurrently and fill evidence gaps in the next round |
| Fast | 1 | 1 | Run one keyword search without planning |
| Deep | 4 | 12 | Follow sources over several rounds using advanced Tavily search and extraction |

Defaults allow four requests per round, three concurrent requests, five results per request and 30 seconds overall. Adjust these limits and `Prompt` in `search.Config`. Planning uses the base model or `search.Config.Model` with its own prompt. Both use the Run counter and token accounting. Conversation model middleware is skipped. Attach any required planner-specific wrappers to the configured model. The runtime cannot strip instructions embedded inside a supplied client. Custom `search.Provider` implementations must support concurrency and context cancellation. For standalone use, call `search.New(cfg)` and `engine.Search(ctx, request, metadata, observer)`. Queries go to the provider, so exclude sensitive data.

### Search sessions and reports

`WithSearch` creates an in-memory session for each Run. Standalone calls are isolated unless they share a context from `ctx = engine.WithSession(ctx)` on the same engine. Scope this context to one identity and policy. Session data and search limits restart after checkpoint recovery. No search cache is persisted.

```go
cfg := search.Config{
    Provider: provider, Mode: search.Auto,
    Limits: search.Limits{
        Requests: 8, Parallel: 3, ExtractPages: 10, CrawlPages: 5,
        PlannerCalls: 4, Timeout: 25*time.Second,
        AnswerTime: 2*time.Second, AnswerCalls: 1,
    },
    DomainPrompt: "Check version-specific claims against official release notes.",
    Citation: search.CiteInHost,
}
```

- Zero session limits add no restriction. The session clock starts at the first search. AnswerTime leaves room before the parent deadline. AnswerCalls applies to the runtime model ledger. Per-search limits still apply.
- Concurrent identical operations share work. The first 128 successful operations are cached, including empty results. Failures consume dispatched request slots. Extract reserves the target count and Crawl reserves the requested limit. These are upper bounds, not vendor charges. A 429 pauses new dispatches for Retry-After or one second by default.
- Inspect `Report.Status` even when error is nil. Use `success` evidence normally, describe gaps for `partial`, distinguish `empty` from `unavailable`. Check `StopReason`, `Warnings` and optional `RetryAt`. Internal deadlines preserve clipped evidence. Parent cancellation always returns an error. For callers relying on errors for timeout or unavailable reports, enable `StrictErrors`. Generic tools discard outputs returned with errors.
- `Report.Stats` separates actual provider calls, reserved pages, planner calls, reused requests and elapsed milliseconds. `FirstEvidenceMS` measures the first valid source, including cache hits.
- Consume `search.evidence.upserted` by source_id, correlating search_id, round and sequence. A page may upgrade a snippet. Both the observer and `Agent.Stream().Recv` deliver `search.evidence.upserted` (Go constant `zhizhi.EventSearchEvidence`) during collection. Read `title`, `url` and `favicon` from the same event's Data. A missing title falls back to the hostname. Use a generic icon when favicon is empty or fails to load. Evidence and favicon URLs match the search results, including all query parameters, even when Policy is configured. Treat these URLs as potentially sensitive when logging or sharing events. Tavily requests favicons for Search, Extract and Crawl. Custom providers may set `search.Result.Favicon`. Treat remote images as untrusted and apply your site's image policy. Reconcile with the sorted final report. Map-only links stay in Links. Observer callbacks must be concurrency-safe and fast. Internal query events can contain raw inputs. The async event bridge only forwards selected search fields. Treat full reports and tool payloads as private.
- Set `Policy` to inspect or redact planner System/Input and provider Query data before dispatch or cache lookup. Return an error to deny. Check every field including URLs and free text. Rewritten targets still need to be known and valid. The default only applies built-in target checks. Authorization, private parameter detection and network enforcement remain host responsibilities.
- In Auto, `QuickStart` can return `search.ActionSearch` or `search.ActionExtract` to skip initial planning. Returning an empty action keeps normal planning. Use `Sufficient` to stop on adequate evidence, otherwise the planner can refine it. Both hooks default to nil. `Rank` optionally replaces score ordering. Ties keep plan order.
- `DomainPrompt` appends guidance while preserving the default checks. Citation modes are `CiteURLs` (default), `CiteInHost` and `CiteFlexible`. These guide the model through the tool description. The host renders its own source cards.

### Following evidence across pages

The agent calls one tool, `smart_search`. Pass a question in `query` and optionally supply known public pages in `urls`. The planner can also use URLs in the question or focus.

```json
{"query":"Which migration steps changed in the latest release? Verify against the guide and release notes.","urls":["https://docs.example.org/"]}
```

Auto and Deep expose only the operations the provider implements. The Tavily adapter supports all four. A custom planning prompt can return any combination of independent operations in the existing `queries` array.

| Planner entry | Go interface | Purpose |
| --- | --- | --- |
| `{"query":"release notes"}` | `search.Provider` | Find pages by keyword. The default action is `search`. |
| `{"action":"map","url":"https://docs.example.org","query":"migration"}` | `search.Mapper` | Discover candidate links on a site. |
| `{"action":"extract","urls":["https://docs.example.org/guide"]}` | `search.Extractor` | Read selected pages. A successful read replaces the snippet and retains the search score and title. |
| `{"action":"crawl","url":"https://docs.example.org","query":"migration steps"}` | `search.Crawler` | Read several related pages on a site. |

Only request URLs and URLs observed in previous rounds are eligible for page operations. Map and crawl results are restricted to the starting hostname. Providers that fetch pages directly must enforce their own network policy during DNS resolution and redirects. Avoid sending private URLs, credentials or signed links. A custom Tavily `Endpoint` remains the exact search URL. For the other operations the adapter replaces a trailing `/search` or appends the operation to the configured path.

Each round receives prior calls, outcomes, discovered links, evidence excerpts and the remaining budget. The default Deep prompt asks the planner to read relevant primary pages for lists, schedules, prices and other changing facts before stopping on snippets. After a successful read it checks for missing or conflicting details. The model selects the operations. A custom `Prompt` replaces this guidance while retaining the available action descriptions. Example 16 reports snippets, pages read and discovered links separately.

The planner can stop with `{"queries":[]}` after the first round. Repeated actions are skipped. Two consecutive rounds without new links or evidence also stop the loop. Use Deep for a sequence such as search → map → extract. Use `SearchOnly: true` to keep keyword planning while disabling page operations.

- `MaxQueries` bounds planned operations including cache hits and failures. A batch extract counts once. Provider billing depends on the operation and pages processed. `MaxResults` also bounds extraction batch size and site traversal results. Tavily accepts up to 20 URLs per extract request.
- `MaxDepth` defaults to 1 in Auto and 2 in Deep. `MaxEvidenceChars` defaults to 24,000 characters across page contents, with up to 600 characters per source for planning and 3,000 for the final report.
- `Report.Queries` records the operations. `Report.Results` holds evidence with a source action. `Report.Links` contains discovered URLs that alone cannot support factual claims. Partial failures retain successful pages and add warnings. `Report.StopReason` records why execution ended.
- `search.query.*` events include the action. Completion events report the number of calls and the stop reason. Example 16 prints source updates as they arrive.

## Tools and schedules

Foreground sessions register `task_create`, `task_list`, `task_get`, `task_update`, `task_pause`, `task_resume`, `task_cancel`, `task_run` and `task_history`. Background runs hide management tools and expose `task_memory_get` and `task_memory_set`. The framework tracks the last run, last success and counts. It stages application memory and commits it on success. Background runs reuse tools registered at initialization, MCP, Skills, approvals and complex planning. Request-scoped tools and temporary permissions do not persist. Set a background allowlist with `WithScheduledToolFilter` and verify the execution identity in a Guard using `zhizhi.TaskFromContext(ctx)`.

Supported rules include `interval`, `daily`, `weekly`, `once` and five-field `cron`. Sunday is day zero. One-time tasks accept RFC3339, local time, today or tomorrow with HH:MM, or a relative delay in seconds. Zone precedence is rule, Metadata, scheduler configuration, then UTC. Containers need IANA time zone data. Omitting the rule schedules the first run after one default interval. Intervals use elapsed seconds. Daily and weekly rules follow the local calendar.

### Run limits and deadlines

For a request to check Go releases every ten minutes for five runs, the model can send these arguments to `task_create`.

```json
{
  "name": "Go release updates",
  "instruction": "Find the latest Go release announcements. List new features and official links.",
  "schedule": {"type": "interval", "interval_seconds": 600},
  "max_runs": 5
}
```

- `max_runs` limits automatic runs over the lifetime of a task. Omit it or set zero at creation for unlimited runs. Each successful automatic claim counts, including failed and interrupted executions. Manual runs and approval resumes consume no extra runs. A consolidated catch-up counts once.
- `expires_at` is an optional RFC3339 deadline such as `2030-06-01T18:00:00+08:00`. No new execution starts at or after the deadline. Existing runs, including those waiting for approval, may finish. Paused tasks can expire.
- Once either limit is reached and no run remains in flight, the scheduler marks the task `completed`, clears its next run time and retains memory and history. Check `scheduled_run_count` using `task_get` or `task_list`. After two runs, set `max_runs: 5` to allow three more.
- `task_update` preserves omitted limits. Use `max_runs: 0` to remove the count limit and `clear_expires_at: true` to remove the deadline. In Go, set `schedule.Definition.MaxRuns` and `ExpiresAt` and clear them explicitly with `ClearMaxRuns` and `ClearExpiresAt`.

### Scheduler lifecycle

`WithSchedule` starts the scheduler automatically and shuts it down with the Agent. For manual lifecycle management, use the following pattern and release resources in reverse order. Each Scheduler binds to one executor. Standalone `schedule.New` accepts an `Executor` directly.

```go
s, err := schedule.New(schedule.Config{Store: store})
if err != nil { return err }
agent, err := zhizhi.New(zhizhi.WithModel(m), zhizhi.WithScheduler(s))
if err != nil { return err }
defer agent.Close(context.Background())
if err := s.Start(serviceCtx); err != nil { return err }
defer s.Close(context.Background())
```

In automatic mode, obtain the scheduler with `s, ok := zhizhi.SchedulerOf(agent)`. `s.Get(ctx, userID, taskID)` verifies ownership. The host must verify the task and user before querying History, Run or Events directly through `s.Store()` or `s.EventStore()`.

## Choosing storage

The built-in `schedule.NewMemoryStore()` requires no database or tables. Applications can implement [schedule.Store](../schedule/store.go) over a database, key-value store or internal service. The host manages data models, connections, migrations, encryption and cleanup. Commit tasks and run records together. Events may use separate storage.

```go
func TaskOptions(tasks schedule.Store, events schedule.EventStore) zhizhi.Option {
    return zhizhi.WithSchedule(schedule.Config{
        Store: tasks,
        EventStore: events,
    })
}
```

| Configuration | Tasks and run history | Events |
| --- | --- | --- |
| Both fields omitted | Memory | Same memory store |
| Only Store, implementing EventStore | Application store | Same application store |
| Only Store, without EventStore | Application store | Process memory, lost on restart |
| Explicit EventStore | Configured Store or default memory | Specified event store |

### Implementation contract

- `Task` and `Run` return `schedule.ErrNotFound` for missing records. `List` matches the complete user ID with stable pagination. `History` lists runs by task, most recently started first. Return independent snapshots without shared mutable references.
- `Ready` is read-only. Follow `Task.ReadyAt` to return due active tasks, active or paused tasks that reached an end condition without an in-flight run, and tasks in any state with expired leases. Persist `MaxRuns`, `ExpiresAt` and `ScheduledRunCount` and save the count atomically when claiming. Legacy records default to unlimited runs, no deadline and zero prior runs.
- `Commit(ctx, next, run, insertRun)` atomically saves a task and optional run. Creation uses version 1. Updates require the previous version to equal `next.Version - 1`. A nil run changes only the task. Enforce uniqueness of both the run ID and the task ID plus trigger key on insert. Preserve both identities on update. Roll back all changes on conflict and return `schedule.ErrConflict`. Use transactions or atomic compare-and-set.
- `Append` requires positive, increasing sequence numbers per run. Duplicates or reversals return `schedule.ErrConflict`. The first visible event after resume may have a sequence above one. `Events` returns records strictly after the cursor in ascending sequence order.
- Scheduler shutdown leaves host storage connections open. Persist tasks and events to recover full history across processes.

### Testing external implementations

Import `github.com/cocoyes/zhizhi-agent-runtime/schedule/storetest` in your tests and replace the example factory with your implementation. Tests write sample records, so each factory must return an independent empty store.

```go
func TestStore(t *testing.T) {
    storetest.Run(t, func() schedule.Store { return schedule.NewMemoryStore() })
    storetest.RunEvents(t, func() schedule.EventStore { return schedule.NewMemoryStore() })
}
```

## Scheduling and recovery

- Default in-memory data disappears on process exit. Reuse the same Store to restart a scheduler. Startup loads due tasks and expired leases. Polling defaults to once per second. Future tasks and history load on demand.
- Defaults allow five concurrent executions and a ten-minute timeout. Runs of the same task never overlap. Missed triggers coalesce into one run. Manual runs preserve the next scheduled time. Pausing, cancellation and edits affect future triggers.
- Claims atomically update the version and insert a unique trigger record. Expired execution leases mark runs interrupted to avoid replaying external side effects. Hosts must still implement idempotent writes. Instances sharing a store should have equivalent capabilities and permissions.
- For suspended approvals, verify the approver and call `s.Decide(ctx, userID, runID, approved)`. Cross-process approval also requires a durable runtime checkpoint store and a compatible tool catalog.
- OnEvent follows event persistence. OnResult follows run state persistence, including suspension. OnError receives scheduling and storage failures. Callbacks run synchronously and may execute concurrently on multiple workers. Queue slow deliveries in the application. Callbacks provide no delivery guarantee.
- Limit retained fields with `PersistMetadata`. Metadata and memory use JSON values. Store large integer IDs as strings to preserve precision. Common credential fields are redacted, but free text may contain personal data. Events can include input, answers, tool calls and search activity. They exclude internal reasoning. Hosts manage access, encryption and cleanup. History has no automatic deletion by default.