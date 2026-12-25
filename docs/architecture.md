# Code structure and package boundaries

The project uses a small set of public Go packages and keeps implementation details under `internal`. Top-level directories should describe a stable API that callers can understand while runtime orchestration evolves independently.

## Layers

```text
Applications and examples
    ↓
zhizhi (Agent facade, configuration, entry points)
    ↓
Public capabilities and extension points
    ├── model / tool / plan
    ├── speech / adapter/speech
    ├── observe / middleware
    ├── checkpoint / policy / route
    ├── mcp / adapter
    └── contract
    ↓
internal
    ├── runtime/exec       Plan compilation, input binding and scheduling
    ├── runtime/react      Bounded model and tool loop
    └── structuredoutput   Structured model output decoding
```

Dependencies flow downward. Internal packages can use public capability packages. Public capability packages must avoid importing the root `zhizhi` package. Caller-facing test utilities such as `eval` can consume the root API. Adapters use narrow interfaces from `model`, `tool`, `middleware` and `contract` to stay independent of the Agent implementation.

## Why these packages are public

| Package | Responsibility | Reason for public access |
| --- | --- | --- |
| `model` | Model protocol and streams | Custom model adapters implement these interfaces |
| `speech` | Real-time duplex speech sessions | Persistent WebSocket connections need a separate lifecycle |
| `tool` | Tools, registry and capability resolution | Applications use these APIs to define tools |
| `plan` | Plan types, planning and replanning | Applications can supply planners and replanners |
| `observe` | Events and traces | Integrations consume runtime telemetry |
| `middleware` | Hooks at execution boundaries | Hosts can add cross-cutting behavior |
| `checkpoint` | Suspended state and persistence interfaces | External stores implement these interfaces |
| `policy` | Retries, fallbacks and failure decisions | Hosts customize safety policies |
| `route` | Request mode selection | Hosts implement custom routers |
| `mcp` | MCP provider configuration | Users configure and manage connections directly |
| `contract` | Stable data types shared across packages | Shared definitions prevent import cycles |
| `adapter` | Third-party integrations | Adapters isolate vendor SDKs and optional dependencies |
| `eval` | Agent evaluation utilities | Library users run evaluations independently |

Avoid generic packages such as `common`, `utils`, `types` and `core`. Name each package after one stable responsibility. If that responsibility is unclear, keep the code with its consumer.

## When to use `internal`

Prefer `internal` whenever any of these conditions holds.

- Only the root runtime or in-repository adapters use the code.
- A type describes an implementation step and has no place in public configuration or extension interfaces.
- Scheduling algorithms, model compatibility measures or safety rules are likely to change frequently.
- Exposing the code would require callers to understand the Agent state machine.

Create a top-level package only when callers need to implement interfaces, construct values, read stable results or reuse a capability independently. Split long files within the same package when possible.

## Package consolidation

| Previous path | Current path | Rationale |
| --- | --- | --- |
| `planner`, `replan` | `plan` | Both manage the plan lifecycle |
| `resolve` | `internal/runtime/exec` | The executor owns input binding |
| `replay` | `observe` | Replay operates on recorded observations |
| `capability` | `tool` | The tool registry provides capability resolution |
| `exec` | `internal/runtime/exec` | Only the Agent facade drives scheduling |
| `react` | `internal/runtime/react` | The runtime owns loop budgets and state transitions |
| `security` | `mcp/security.go` | MCP is the sole consumer of these helpers |
| `runtimeerr` | Root `errors.go` | The Agent exposes structured errors through `zhizhi.RuntimeError` |

## Review checklist for new packages

Before adding a top-level directory, answer all four questions.

1. Must external callers import the package directly?
2. Does it have a stable vocabulary and a purpose beyond grouping helper functions?
3. Can it interact with neighboring packages through narrow interfaces without introducing cycles?
4. Are maintainers prepared to preserve public API compatibility as the package changes?

If any answer is no, prefer an existing package or `internal`.
