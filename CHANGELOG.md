# Changelog

## Unreleased

### 1.1.6 – Smart search

- Stream source titles, URLs and optional favicons through observers and
  `Agent.Stream()`. Stable source IDs let clients update snippets in place
  when page content arrives.
- Preserve evidence on internal timeouts and partial failures. Check
  `Report.Status` even when the error is nil, or opt into `StrictErrors`.
- Share request budgets, concurrency limits, cached results and rate-limit
  cooldowns within a Run. Count separately configured search models against
  the same model budget and isolate planning from conversation middleware.
- Fix deduplication across languages and time ranges. Add optional Auto
  shortcuts, ranking, citation, domain guidance and outbound policy hooks.


## 1.1.1 - 2026-11-01

- Added opt-in execution of explicitly approved Skill Python scripts using the
  official Docker Go SDK, disposable containers, and reusable images.
- Added task-scoped workspaces, confined file snapshots, resource and output
  limits, cancellation, cleanup, and structured script results.
- Integrated script tools with existing Agent execution, confirmation,
  checkpoint/resume, and observability mechanisms.
- Added mock-based tests, opt-in Docker integration tests, and a runnable example
  with a dependency-image Dockerfile.
- Reorganized the English and Chinese READMEs around installation and usage,
  added the Zhizhi official website, and aligned the SDK version with the release.

## 1.0.7 - 2026-09-14

- Added a provider-neutral realtime `speech` contract, deliberately separated
  from the bounded LLM `model.Model` interface.
- Added a Doubao duplex realtime speech adapter with audio streaming, ASR/TTS
  events, mute/unmute, response cancellation, context items, and graceful close.
- Added parallel function-call execution backed by the existing typed tool
  registry, including stable wire-name mapping and explicit side-effect safety.

## 1.0.5 - 2026-09-05

- Added deterministic semantic compatibility checks for replanned capability
  replacements, backed by explicit semantic groups and fallback allowlists.
- Preserved successful step results across replans and prevented ambiguous
  writes from being retried, replaced, or reported as completed.
- Made execution evidence distinguish plan step IDs, requested and executed
  capabilities, actual tool IDs, receipts, attempts, and fallback counts.
- Added unknown-safe conditional execution and schema validation for condition
  source paths and value types.

## 1.0.4 - 2026-09-05

- Completed the P0 execution contract: multimodal messages, named/required tool
  choice, JSON Schema response formats, per-run tools/options, model/tool/
  planner/replanner/agent middleware, bounded agentic steps, unified lifecycle
  stream events, accurate cumulative statistics, and injectable unique run IDs.
- Added versioned suspend/checkpoint/resume for simple and complex runs, with
  catalog-drift checks, completed-step replay, receipt preservation, and stale
  checkpoint invalidation.
- Added optional streaming tools with aggregation for `Run` and tool-delta
  delivery for `Stream`.
- Added lazy/eager MCP lifecycle management, optional/required isolation,
  single-flight connection, refresh generations, reconnect backoff, and bounded
  close.
- Added explicit model capability negotiation and concurrency-safe tool
  registry duplicate detection.

## 1.0.0 - 2026-09-01

- Public stateless Agent API with chat, streaming, planning, replanning, tools, and MCP.
- Capability-driven routing and dependency-safe parallel execution.
- Schema validation, retries, fallback, deadlines, budgets, guards, confirmation gates, and action receipts.
- JSONL observability, replay traces, evaluation primitives, and MCP trust-boundary controls.
