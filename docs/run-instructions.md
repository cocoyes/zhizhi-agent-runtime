# Dynamic instructions for a single run

A run can combine direct instructions, provider callbacks and an optional in-memory domain catalog. The runtime loads the instructions, takes a snapshot and injects them into model requests. The application controls the data sources and trust level. It can delegate domain selection to the run model.

## 1. Existing prompt behavior and gaps

`WithSystemPrompt` configures the Agent. Simple Run and Stream assemble the system prompt, history and current input in one `ModelInput`, then append assistant messages and tool results. Complex runs build the conversation with `requestMessages`. ReAct steps append goals and tool restrictions. The final composer adds factual constraints and structured evidence.

`plan.ModelPlanner` and `plan.ModelReplanner` construct their own system messages and structured output requests. Repairs can request another response. Neither planner automatically reads the Agent's SystemPrompt. Initial recovery may answer directly with tools disabled or create a bounded agentic step. Changing only the base conversation would miss planning calls. Loading external data in model middleware would repeat the lookup on every request.

## 2. Design decisions

- Run applies options when building Agent middleware and again for execution. Options only copy direct instructions and register providers. Loading runs after configuration and metadata merging, before routing and initial planning. Stream loads synchronously before returning the stream. Existing MCP tool selection precedes loading.
- Each provider pointer registers once per run. Providers load sequentially in registration order. Each receives an independent history copy including multimodal parts and tool calls. Copies omit `ResponseMeta.Metadata` because it may contain arbitrary mutable objects. Read request metadata with `zhizhi.MetadataFromContext(ctx)` and treat nested values as read-only.
- The snapshot stores direct instructions first, followed by copied provider results and any matched domain prompt. Its entries contain only strings and booleans. Parallel steps share a read-only snapshot. Each run has its own snapshot. Shared provider callbacks must support concurrent use. Leave provider fields unchanged during execution.
- Simple runs inject once when building the input and reuse it on later calls. Complex runs follow the time prompt decorator pattern, building a new message slice before Generate. The runtime copies built-in model planners by value before wrapping their models to avoid modifying shared instances. Deterministic tool steps require no model calls.
- Select global and matching stage instructions, trim whitespace, discard blanks and deduplicate exact text. Conflicting trust labels resolve to user content. Supplemental developer guidance precedes existing system messages and explicitly defers to runtime rules. User content uses the user role after leading system messages. Preserve the relative order of original messages. Deduplication applies only to dynamic entries.
- Tool catalogs, filters, confirmation, permission checks, budgets, structured validation and factual constraints retain their existing behavior. Models can misunderstand prompts. Enforce permissions and write restrictions in code.

## 3. Files changed

| File | Change |
| --- | --- |
| [instructions.go](../instructions.go) | Public API, history copying, loading, deduplication, role assignment and model wrapping |
| [domain.go](../domain.go) | In-memory domain catalog, constrained selection and fallback |
| [domain_test.go](../domain_test.go) | Domain selection, error handling and streaming tests |
| [runoption.go](../runoption.go) | Per-run providers and instructions in runConfig |
| [agent.go](../agent.go) | Run, Stream, planning, execution, replanning, final composition and resume |
| [recovery.go](../recovery.go) | Initial recovery with tools disabled |
| [instructions_test.go](../instructions_test.go) | Scripted models exercising runtime flows |
| [examples/21-run-instructions/main.go](../examples/21-run-instructions/main.go) | Runnable application example |
| [This guide](run-instructions.md) | API, lifecycle, verification and limitations |

## 4. API and usage

The following public signatures summarize the API. Section 7 contains a complete example.

```go
type InstructionStage string
type RunInstruction struct {
    Text string
    Stage InstructionStage
    Trusted bool
}
type InstructionContext struct {
    Input, UserID, SessionID string
    Messages []model.Message
}
type RunInstructionProvider struct {
    Load func(context.Context, InstructionContext) ([]RunInstruction, error)
    Optional bool
}
func WithRunInstructions(values ...RunInstruction) RunOption
func WithRunInstructionProvider(p *RunInstructionProvider) RunOption
```

| Stage | Scope |
| --- | --- |
| Zero value | All stages below |
| InstructionPlanner | Initial planning and structured output repair |
| InstructionExecutor | Simple Run and Stream calls and regular agentic steps |
| InstructionRecovery | A tools-disabled answer or bounded agentic loop after initial planning fails |
| InstructionReplan | Replanning and its structural repairs |
| InstructionFinal | Final composition in complex runs, including after resume |

Expand a slice to pass multiple instructions directly. Simple answers use the Executor stage.

```go
instructions := []zhizhi.RunInstruction{
    {Text: "Please keep the answer brief."},
    {Stage: zhizhi.InstructionFinal, Trusted: true, Text: "List each confirmed result separately."},
}
resp, err := a.Run(ctx, req, zhizhi.WithRunInstructions(instructions...))
```

Loading errors stop execution by default. Inspect the cause with `errors.Is`. With `Optional: true`, a failed provider's entire result is discarded and other instructions remain available. Cancellation, deadlines, invalid stages, nil providers and nil Load functions always return errors. Pass ctx to external I/O. The runtime cannot forcibly interrupt a callback that ignores cancellation.

### Selecting a domain from an in-memory catalog

Register reviewed developer prompts once when creating the Agent. Enable selection separately on each Run or Stream that needs it. No provider callback or external search service is required.

```go
a, err := zhizhi.New(
    zhizhi.WithModel(llm),
    zhizhi.WithDomainInstructions(map[string]string{
        "Product returns": "Explain how to request a return. Never promise approval.",
        "Billing":         "Distinguish pending charges from settled payments.",
    }),
)
if err != nil {
    return err
}
defer a.Close(ctx)

resp, err := a.Run(ctx,
    zhizhi.Request{Input: "How do I return my purchase?"},
    zhizhi.WithRunDomainSelection(true),
)
if err != nil {
    return err
}
fmt.Println(resp.Text)
```

The option copies the map, ignores blank keys and values, and builds a sorted enum once. A later registration replaces the catalog. Only put trusted application instructions in the map. Selection is per run, with no automatic persistence by SessionID. To apply a session preference, pass its boolean value to `WithRunDomainSelection` on every call.

After routing, the model receives the current input and one required output tool, `zhizhi_select_domain`. Its `domain` enum contains all registered names and the empty string. The selection request excludes conversation history and catalog prompt bodies. The tool only constrains output and never dispatches an application tool. A response such as `{"domain":"Product returns"}` selects the exact local key. Only the corresponding stored value joins the trusted global instructions. The model cannot supply prompt text through the selection response.

Empty or unknown names, multiple calls, malformed arguments, provider errors and selector timeouts leave the existing instructions intact. Unsupported tool calling, blank input and empty catalogs skip selection. The selector uses a child context with a five-second ceiling and at most half the remaining request time. Model adapters must honor cancellation. Parent cancellation still stops the run.

Selection uses the existing model middleware and counts against the model budget even on failure. The runtime skips selection if it would consume the last call for an answer or the last two calls for built-in complex planning and composition. Budget separately for tool follow-ups, middleware retries and repairs. Once selected, the same prompt applies to all supported stages and survives checkpoint resume. Neither replanning nor resume triggers a new selection.

## 5. Lifecycle and injection

```mermaid
flowchart TD
    A[Run or Stream] --> B[Build run configuration and merge metadata]
    B --> C[Load each distinct provider once]
    C -->|Required load failed or canceled| X[Return error]
    C -->|Success or optional error skipped| D[Direct and provider instructions]
    D --> E{Route}
    E --> S[Optional domain selection]
    S --> T[Read-only snapshot with any match]
    T -->|Simple| F[Inject Executor instructions once]
    F --> G[Model and tool loop]
    T -->|Complex| H[Planner and repair]
    H -->|Valid plan| I[Parallel steps and Executor]
    H -->|Fallback allowed| J[Recovery]
    I -->|Replanning allowed| K[Replan and repair]
    K --> I
    I --> L[Final Composer]
    J -->|With tools| L
    J -->|No tools| M[Direct answer]
    G -->|Await approval| N[Save model input]
    I -->|Await approval| O[Save snapshot and execution state]
    N -->|Resume| G
    O -->|Resume| I
```

Resume uses the original resolved instructions. Passing new instructions or providers to Resume leaves the snapshot unchanged. Simple checkpoints already contain the complete model input. Complex checkpoints also store the snapshot and recovery flag. Resume wraps the execution and composition models again. Older checkpoints missing the new fields use an empty snapshot.

## 6. Test results and compatibility

On Windows amd64 with Go 1.25.0, `go test ./...` passed, including tests/e2e and example compilation. After adding the streaming retry case, all seven new tests passed under `go test -race -ldflags=-linkmode=external . -run TestRunInstructions`. The default race test executable exited at startup with `0xc0000139` on this machine. External linking worked. The example was compiled without calling a live model service.

| Scenario | Verified behavior |
| --- | --- |
| Simple execution | Registering one pointer twice loads it once across two model calls. History stays intact and the next run inherits no instructions. |
| Initial recovery | Planning, repair, two bounded execution calls and final composition produce five model calls, one tool call and one provider load. |
| Replanning | A tool failure triggers a patch. Planning, replanning and composition receive their own instructions after one load. |
| Concurrency | Four runs on one Agent each execute two steps in one batch. Twelve model calls share four loads with isolated preferences. |
| Failure policy | Required failure, optional failure and cancellation during loading follow the configured policy. |
| Suspension and resume | A write waits for confirmation. Resume uses the original snapshot without reloading. |
| Streaming retry | The initial failure, retry and follow-up after tool execution take three attempts and one load. |

Direct instructions and providers add no runtime model calls. Opting into domain selection adds one selection request when eligible. No new dependencies are required. Existing APIs remain compatible.

## 7. Loading domain knowledge with a custom provider

This example looks up preferences by user ID and matches a reviewed store policy against the request. In production, use authenticated identity in Load to query an authorized knowledge base. Keep user preferences and unreviewed retrieval results at the default user trust level. Set `LLM_BASE_URL`, `LLM_API_KEY` and `LLM_MODEL`, then run `go run ./examples/21-run-instructions` for the repository example. The code below uses English sample data.

```go
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	zhizhi "github.com/cocoyes/zhizhi-agent-runtime"
	"github.com/cocoyes/zhizhi-agent-runtime/adapter/model/openaicompat"
)

func main() {
	ctx := context.Background()
	a, err := zhizhi.New(zhizhi.WithModel(openaicompat.New(openaicompat.Config{
		BaseURL: os.Getenv("LLM_BASE_URL"), APIKey: os.Getenv("LLM_API_KEY"), Model: os.Getenv("LLM_MODEL"),
	})), zhizhi.WithSystemPrompt("Do not invent order status."))
	if err != nil {
		panic(err)
	}
	defer a.Close(ctx)

	// Business-owned data. Only reviewed guidance may be marked trusted.
	preferences := map[string]string{"demo": "Please answer briefly in English."}
	provider := &zhizhi.RunInstructionProvider{
		Load: func(ctx context.Context, in zhizhi.InstructionContext) ([]zhizhi.RunInstruction, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			hints := []zhizhi.RunInstruction{{Text: preferences[in.UserID]}}
			if strings.Contains(in.Input, "return") {
				hints = append(hints, zhizhi.RunInstruction{Trusted: true, Text: "Start a return under Support on the order details page. Never promise approval."})
			}
			return hints, nil
		},
	}
	resp, err := a.Run(ctx, zhizhi.Request{Input: "Where can I request a return?", UserID: "demo", SessionID: "s1"},
		zhizhi.WithRunInstructionProvider(provider),
		zhizhi.WithRunInstructions(zhizhi.RunInstruction{Trusted: true, Text: "Give the steps first."}),
	)
	if err != nil {
		panic(err)
	}
	fmt.Println(resp.Text)
}
```

## 8. Limitations and possible extensions

- Instructions consume context space. The runtime does not truncate them automatically. Applications can filter by stage and set length limits and loading timeouts.
- Global instructions reach all listed stages. Routing, MCP preselection, independent models inside tools and fully custom planners or replanners receive no automatic injection. A future integration hook could support custom stages.
- Checkpoints, model middleware and some detailed observer events can contain instruction text. Exclude credentials, protect storage and redact logs. Optional providers can record sanitized failure metrics in their callbacks.
- Distinct provider pointers load separately even with the same function. Isolate external cross-run caches by identity, permissions and version.
