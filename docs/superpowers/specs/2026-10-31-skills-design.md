# Discovering and running Skills on demand

The user approved option B and the detailed design. The corresponding implementation plan records execution and verification.

## Goals and scope

Add local Skills to zhizhi-agent-runtime. Scan application-supplied directories for SKILL.md and retain names, descriptions, absolute directories and versions in memory. Support multiple directories and repeated loads. By default, the main LLM receives only two fixed Skill functions, `skills.search` and `skills.invoke`. Keep the full catalog and bodies out of the default prompt.

Search returns a bounded candidate set. Invoke loads and executes the body only after model selection. The host Guard and Confirmation still control human authorization. Search grants no permission for side effects.

The first version excludes vector databases, file watchers, arbitrary shells and Skill-generated input schemas. Treat Skill directories as controlled deployment inputs. The framework provides no OS-level isolation against an attacker who can replace files concurrently.

## Decision and alternatives

**B (selected)** combines fixed tools, server-side retrieval and an internal executor. The model sees a stable catalog, discovers capabilities during execution and uses existing Tool and planner interfaces.

**A** selects and injects a Skill body before execution. It takes less code but lacks explicit model invocation and limits discovery during a run.

**C** registers each Skill as a tool after search. This intuitive approach requires catalog lifecycle changes across simple, complex, streaming and resumed execution. Ordinary SKILL.md files also lack function schemas. Defer this option.

## Architecture and dependencies

- `mcp.CapabilityProvider` supports on-demand selection. Its Select sends all provider metadata to the model. Skills must avoid this overhead.
- `tool.Tool` supplies Spec, ModelSpec and Call. `Registry.ModelSpecs` builds the model function catalog.
- Inherit each run's registry, modelCounter and budget.Ledger.
- `internal/runtime/react.Runner` can execute Skills and produce evidence, actions and continuations.
- `checkpoint.Store` provides persistence and single-use approval claims. Keep recovery state durable.

The new public skill package owns the catalog, parsing, search and protocol data. The root package integrates it with the Agent and internal ReAct runner through an Executor adapter. Keep skill independent of the root package and internal/runtime/react to prevent cycles.

## Proposed public API

```go
catalog := skill.NewCatalog(skill.CatalogOptions{})
report, err := catalog.LoadRoot(ctx, "/srv/skills")
// Loading the same normalized root again rescans and atomically replaces its snapshot.
report, err = catalog.LoadRoot(ctx, "/srv/skills")

agent, err := zhizhi.New(
    zhizhi.WithModel(llm),
    zhizhi.WithTools(applicationTools...),
    zhizhi.WithSkillProvider(catalog, zhizhi.SkillOptions{
        AllowedTools: []string{"documents.read", "documents.write"},
    }),
)
```

The implementation plan confirms names and signatures. These behaviors form the contract. AllowedTools is an explicit application permission ceiling. An empty set grants no underlying tools. Intersect AllowedTools with request-filtered tools and policy. Exclude skills.search, skills.invoke and indirect Skill execution paths.

Expose Catalog, Metadata, LoadReport, Searcher, Executor and stable sentinel errors. Introduce interfaces only where another implementation is genuinely useful.

## Catalog loading and memory

Metadata stores name, description, Dir, SkillFile, Root and the SKILL.md SHA-256 digest. Catalog owns root snapshots and a global generation. Return copies of metadata and keep internal maps private.

LoadRoot accepts one Skill directory or a root containing multiple Skills. Resolve the root symlink and normalize to an absolute path. Recursively scan regular SKILL.md files without following directory symlinks. Once a Skill root is found, exclude nested SKILL.md files in its references, scripts and assets from registration.

Use the existing yaml.v3 library for leading YAML front matter. Require nonempty string values for name and description. Support quoted and multiline descriptions and tolerate unknown fields. Validate UTF-8 and configure limits on file size, front matter, Skill count and depth. Suggested defaults are 1 MiB per body, 64 KiB of front matter, 10,000 Skills per root and depth 32.

Stream metadata and compute the body fingerprint during initialization, then discard the body. Only invoke loads the body into the execution context.

Build candidate snapshots outside the lock. Briefly lock publication, recheck cross-root name conflicts and swap the entire snapshot. Serialize concurrent LoadRoot calls for one root. Readers need no scan lock. Identical reloads are no-ops. A complete root snapshot determines updates, removals and additions. Keep the old snapshot on scan, parse, permission or conflict errors. Report added, updated, removed, unchanged and generation.

Reject overlapping roots and duplicate names across roots by default. Treat name as a stable logical ID. Never interpolate it into file paths or model function names.

## Search protocol

```json
{"query":"Read and organize PDF content","limit":5}
```

Return only selection_id, candidate names, descriptions, fingerprints and a truncation indicator. Absolute paths remain on the server.

The default limit is 5 and the maximum is 10. Reject blank queries. Empty results issue no selection_id. Rank normalized names and descriptions deterministically by exact name, partial name and description match, breaking ties by name. Handle Chinese substrings and Latin terms without relying on whitespace alone. Verify retrieval with representative Chinese and English queries. Semantic equivalence is outside the initial scope. Custom Searcher implementations must pass final catalog membership and count checks.

Generate an unpredictable random selection_id on the server bound to the execution scope, candidate names and fingerprints. Cap candidate and ticket totals per run. Tickets default to 15 minutes and store only selected candidates. Repeated explicit invocations are allowed while valid. Tickets provide no idempotency guarantee. Underlying tool policies govern writes. Invoke never retries automatically.

Tool descriptions should direct the model to search first when an installed workflow may help, fall back to existing capabilities on no match and avoid claiming a Skill ran without execution. Search is read-only, safe and retryable.

## Invocation protocol and execution

```json
{"selection_id":"...","skill_name":"pdf","task":"Extract the conclusions from the specified report"}
```

Invoke validates scope, expiry, candidate membership and the current file fingerprint. Return stable errors requesting a new search on mismatch. A name or disk path alone is insufficient. Hash and execute the same bytes from one read. Catalog reload preserves running body snapshots. Pending invocations must match current metadata.

Executor receives the loaded Skill, task and host execution scope. Pass the body as bounded workflow guidance in a child context subordinate to host system policy. Explicitly supply necessary task context. Avoid copying full conversation history or sensitive data by default.

Results include status, text, skill_name, fingerprint, evidence and actions. Success means the internal runner reached its termination condition with no unknown action. Preserve existing evidence and actions in outer responses even on child tool errors.

The invoke Spec declares delegated execution and disables automatic retries. Default tool.Func read/safe metadata could hide child writes, while SideEffectUnknown handling could classify every successful invocation as unknown. Define composite execution in the shared runtime contract. Let actual child tools report effects and confirmation requirements independently of tool names.

Add an optional backward-compatible Composite field to tool.Result carrying all Evidence, Actions, Status and, on suspension, PendingInvocation and a versioned Continuation. A registered root adapter decodes typed JSON state. Never serialize Go functions or contexts. Ordinary tools keep Content/Action. A shared handler for simple, streaming and scheduled calls collects evidence and actions even on error before deciding failure or suspension. Extend scheduler StepResult to retain full collections and keep its single Action field for compatibility.

## Referenced resources and scripts

The internal runner reads references, scripts and text templates by relative path within the active Skill. Bound single-file and cumulative reads. Reject absolute paths and escapes via `..` or symlinks. Check resolved paths against the Skill root and record resource fingerprints. Keep binary assets out of prompts by default.

The runner may read scripts referenced by SKILL.md. Execution requires an explicitly authorized application tool. Grant no general shell access. External business files remain accessible only through business tools.

## Run scope and budgets

Each Run or Stream creates a SkillScope containing tickets, execution state and a permission snapshot. The global Catalog manages files only. Keep user state isolated across concurrent sessions.

Bind the two Skill tools after ordinary and on-demand MCP tools have been filtered and wrapped. Apply the same middleware. Reuse wrapped child tools, the counted model, budget context, cancellation and absolute deadline. Count each Skill call and actual child call once each. Charge child model calls against local and request budgets.

Defaults allow 8 internal iterations, 16 child tool calls and execution depth 1. Cap local budgets at remaining request allowances. Local settings can only tighten limits. Parallel plan steps use distinct invocation IDs and share the request ledger.

Use the request registry for permission intersection. An agentic step registry may contain only the Skill tools. Authorizing skills.invoke grants access to the application's preconfigured delegation permissions and no additional tools. Document this in planner tool descriptions and public docs. The first version omits per-step delegation allowlists. Use request filters or a more restricted Agent for narrower access.

## Confirmation and resume

Propagate structured suspension when a child needs confirmation. Avoid restarting invoke after a generic error. Persist the outer pending call, invocation ID, Skill and resource fingerprints, authorized tool fingerprints, ticket candidates, ReAct continuation, completed evidence and actions, cumulative budget and original deadline.

Every checkpoint retains the full SkillScope grants and active invocations, including ordinary tool suspension after search. Restore scope before any dispatch. Ordinary suspension preserves the original ticket TTL. Only persisted continuations of started invocations qualify for the exception below. Treat legacy checkpoints without SkillScope as empty scopes.

Resume rebuilds the scope and tool bindings, then verifies outer and inner catalog fingerprints. Return drift on changes to the body, previously read resources or permissions. New invocations follow the original TTL. Validated pending continuations can proceed under checkpoint authorization without searching again. Confirmation binds only the exact pending child tool ID and arguments. Approval never extends to all future calls.

Consume authorization through the single-use Store.Delete claim before dispatch. Continue at the exact unexecuted child call without replaying writes. On rejection, return evidence through the existing degraded termination path. Never retry a write with unknown outcome automatically.

Share composite handling across simple runs, complex agentic steps, streams and resume. Versioned nested fields may extend opaque checkpoint State. Preserve compatibility with existing v2 checkpoints without Skills. Document a compatibility strategy before changing any public format version.

## Observability and errors

Extend observer events with skill.catalog.loaded, skill.search.completed and skill.invoke.started/completed/failed/suspended/resumed. Correlate run ID, invocation ID, Skill name, generation, fingerprint, duration and counts. Exclude bodies, full tasks, resources and absolute paths by default. Follow existing opt-in details behavior.

Provide errors.Is matches for not found, invalid metadata, duplicate name, selection expired, selection mismatch, catalog drift and resource denied. Include diagnostic context while keeping server paths out of default model responses. Return structured Tool Results for model-correctable search and selection errors. Propagate infrastructure and budget errors through the existing error chain.

## Verification and delivery

Target tests to risks and avoid repeated full builds.

1. Initial loads, reloads, deletions, conflict and failure rollback, concurrent reads and reloads.
2. Chinese and English retrieval, top-K caps and default prompts without full catalogs or bodies.
3. Selected body loading only, cross-scope ticket rejection and version drift detection.
4. Path and symlink containment, size limits and cancellation.
5. Permission intersection, recursion prevention, single budget charges and action evidence on internal failures.
6. Simple, complex and streaming resume without duplicate writes. Concurrent Resume attempts must dispatch once.

Provide an offline fake-model example and Chinese and English READMEs. Explain loading, execution, lifecycle, permissions and reloads in public API docs. Add GoDoc to exported types. Deliver catalog and search, execution integration, then resume and documentation, with targeted verification at each stage.

## Implementation discretion

Implementers may choose file boundaries, internal locking and ranking scores within this contract. Suggested files include skill/catalog.go, loader.go, search.go, provider.go, errors.go, root skill.go and an internal composite execution module. Leave unrelated MCP and agent.go refactoring outside this work.
