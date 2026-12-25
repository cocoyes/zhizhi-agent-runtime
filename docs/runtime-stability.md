# Planning reliability fixes and migration (2026-10-23)

Initial plans and patches now share a step contract. The runtime reserves budget before each call. This change left business tools and caller module caches untouched and did not publish a release or change tags.

## Configuration and defaults

Built-in planners and replanners now allow one repair by default, down from two. Initial recovery requires explicit opt-in.

```go
repairs := 1
a, err := zhizhi.New(
    zhizhi.WithModel(m),
    zhizhi.WithTools(tools...),
    zhizhi.WithBudget(zhizhi.Budget{
        MaxModelCalls: 8, MaxToolCalls: 4,
        HardTimeout: 60 * time.Second,
    }),
    zhizhi.WithPlannerRecovery(zhizhi.PlannerRecoveryPolicy{
        MaxRepairAttempts: &repairs,
        InitialFallback: zhizhi.InitialFallbackBoundedAgentic,
        MaxFallbackTools: 2,
    }),
)
```

A nil `MaxRepairAttempts` allows one repair. Point it to zero to disable repairs or two to retain the previous limit. Negative values are invalid. An empty `InitialFallback` or `disabled` turns recovery off. The `bounded_agentic` strategy requires `MaxFallbackTools > 0` and limits actual calls independently of catalog size. Request-level `MaxModelCalls` and `MaxToolCalls` still interpret zero as unlimited. Hosts should set finite limits. Each step requires a positive `tool_budget.max`.

The corresponding YAML setting is `runtime.planner_recovery`.

```yaml
runtime:
  max_model_calls: 8
  max_tool_calls: 4
  hard_timeout: 60s
  planner_recovery:
    max_repair_attempts: 1
    initial_fallback: bounded_agentic
    max_fallback_tools: 2
    disable_output_tool: false
```

The default protocol sends the shared step union schema through a synthetic function tool. Provider support for strict schemas varies. If a provider rejects union tool schemas, set `disable_output_tool: true` for schema-guided prompting with JSON mode where supported. Both paths strictly decode and validate the same schema, step semantics, catalog and inputs locally. HTTP and capability errors propagate directly without protocol switching or recovery. Custom `ModelPlanner` and `ModelReplanner` instances can set `MaxRepairAttempts` and `DisableOutputTool` directly.

## Output contract

New model output must specify `mode`. A tool step requires `id` and `capability` and may include static input, bindings, dependencies and a condition. An agentic step requires a nonempty `goal`, `success_criteria`, resolvable nonempty `capabilities` and a finite `tool_budget`. It must omit `capability` and `bindings`. The bounds `0 <= min <= max` and `0 <= required_successes <= max` apply independently. Unknown fields and implicit type coercion are rejected.

```json
{
  "version": 1,
  "steps": [{
    "id": "lookup-chain",
    "mode": "agentic",
    "goal": "Handle the request using observed tool results",
    "success_criteria": "Ask for missing information and never guess lookup results",
    "capabilities": ["lookup"],
    "tool_budget": {"min": 0, "max": 2, "required_successes": 0}
  }]
}
```

Custom Go planners and legacy in-memory objects can use `Plan.Normalize` to fill an empty tool mode and normalize redundant zero values. Normalization never infers an agentic goal from a title or ID. New model output follows the strict schema. `remove_steps` accepts only an array of strings. Hosts must convert legacy object arrays during versioned migration. A patch preserves plan ID and Goal and increments Version. Mode changes are disabled by default. Agentic replacements cannot expand the original tool set. Tool replacements must respect catalog fallback declarations, semantic groups and side-effect compatibility.

Outputs without a schema cannot provide fields for deterministic bindings or conditions. Use a bounded agentic step to chain such observations.

## Recovery and permissions

Initial recovery requires explicit configuration, exhausted candidate validation, a valid request and context, remaining model budget and no prior dispatch of application tools. The runtime builds a single step in code without requesting another graph. The recovery catalog contains all tools remaining after host filtering and can exceed the minimum needed. Every call still checks guards, confirmation and argument schemas. The local tool limit is the smaller of the configured cap and remaining request allowance. With no tools or allowance, the model gets one tools-disabled attempt to answer or ask for clarification.

Provider failures, cancellation, timeouts and budget errors never trigger initial recovery. Neither replan nor Resume enters this path. A failed recovery cannot regenerate the graph to reset its local budget. The runtime reports `degraded` with `INITIAL_PLAN_RECOVERED`. Recovery alone does not establish that the user goal was met.

Patches cannot replay successful writes by changing arguments, dependencies or capabilities, or introduce another write under a new node ID after a write. An unknown write outcome or a later failure within a step that already wrote data stops graph execution and yields a degraded answer based on observed facts. Even after successful transport, a `SideEffectUnknown` tool without a trusted Action receipt records an unknown outcome and stops automation. Agentic approval continuations retain receipts, messages, pending original calls and local usage. Approval matches the exact tool ID and arguments.

## Hard budgets and checkpoints

The runtime atomically reserves a model call before each Generate or Stream, including catalog selection, planning, repairs, agentic execution, replanning, final composition and middleware retries. Stream chunks cost no additional calls. After input validation, each actual application tool dispatch reserves one tool call, including failures, retries and fallbacks. Parallel steps share a ledger. Middleware forwarding incurs no duplicate charge. A new dispatch counts separately.

The ledger cannot see opaque network retries or failover inside a host model, or external requests that custom planners and tools send outside the runtime model and dispatch boundaries. Route such calls through shared budgeted interfaces. The ledger alone cannot bound all provider network traffic.

Checkpoint version 2 persists usage, original limits and the earliest absolute deadline. Approval wait time counts toward HardTimeout. Resume takes the stricter of the original and current limits without replenishing time or quota. Version 1 is rejected because older complex checkpoints can lack accurate usage. Never assume zero usage. Resolve or terminate pending legacy approvals before upgrading.

`Store.Delete` consumes an approval exactly once. Durable stores must delete atomically and return `checkpoint.ErrNotFound` for missing records to prevent simultaneous resume across instances. Approval is consumed before dispatch. A failed dispatch cannot reuse the checkpoint. Further approval requires a new checkpoint. The application still owns idempotency and reconciliation of unknown write outcomes.

## Errors and safe events

Declare `var failure *plan.StructuredOutputError` and use `errors.As(err, &failure)` to inspect Phase, Kind, RFC 6901 Path, Attempts, RepairAttempts, Recoverable and Cause. Phase is `initial_plan` or `replan`. Kind is one of `candidate_missing`, `decode`, `schema`, `semantic` and `capability_reference`. Attempts includes initial generation. RepairAttempts counts repairs only. Recoverable indicates potential eligibility by error category. A model failure during repair retains both the model cause and the preceding validation error and sets Recoverable to false.

`RuntimeError` retains Unwrap and distinguishes cancellation, timeout, budget, model and structured output failures. `errors.Is(err, zhizhi.ErrBudgetExceeded)` still works. Structured output Error() omits candidates, arguments and user text. Keep the underlying Cause in restricted diagnostics and out of public logs.

Default observer Data includes the following fields.

| Event | Fields |
| --- | --- |
| planner.candidate.invalid / replan.candidate.invalid | attempt, kind, path, model_id, latency_ms |
| planner.repair.started / replan.repair.started | repair_attempt, attempt, kind, path, model_id |
| planner.repair.completed / replan.repair.completed | repair_attempt, validation_succeeded, latency_ms, kind, path, model_id |
| planner.recovery.started / completed | strategy, reason_code, allowed_tool_count, remaining_model_calls, remaining_tool_calls, plus outcome on completion |
| budget.exhausted | dimension, limit, used, operation |

`model.completed` signals receipt of the model response. `repair.output` carries the raw repair response in Details. `repair.completed` signals completed validation. Standard error events use fixed codes and omit application error text. JSONL includes sensitive payloads only with explicit `observe.WithDetails()`. Restrict access and retention. Use kind, phase and strategy as metric labels and exclude user text and step IDs.

After upgrading, remove custom `InitialPlanRecovery` registration, error string matching and duplicate recovery paths. Roll out gradually. Disabling initial fallback leaves schema, budget and redaction fixes active.

Local scripted tests cannot establish union schema compatibility across providers. Before release, sample actual providers for support, first-pass validity, repair and recovery rates and P95 latency. This change includes no live provider acceptance claim.
