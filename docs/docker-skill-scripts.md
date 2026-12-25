# Running Skill scripts in Docker

## Integration with the existing architecture

| Area | Integration |
| --- | --- |
| Skill registration and management | `skill.Catalog.LoadRoot` scans and reloads atomically. The script registry records only execution permissions granted by the application. |
| SKILL.md parsing | YAML front matter supplies `name` and `description`. Other fields grant no script permissions. Metadata also stores SHA-256. |
| Paths | `skill.Metadata` stores absolute `Dir`, `SkillFile` and `Root` paths and omits them from JSON by default. |
| Model guidance | `skills.search` returns a few candidates. `skills.invoke` checks the selection ticket before reading the body and creating an internal ReAct runner. |
| Files and commands | The existing `skill.read_resource` is restricted. Previously there was no process execution or general workspace. No shell is exposed. |
| Registry and calls | Reuse `tool.Tool`, `Registry`, JSON Schema, request filters, middleware, Guard, Confirmation and call budgets. |
| ReAct and plans | `skills.invoke` can be a regular plan step or a tool in an agentic step. The selected Skill's internal runner executes script tools. |
| Context, timeout and errors | Inherit cancellation and absolute deadlines, apply the executor timeout and retain structured results, action receipts and composite tool facts. |
| Workspace | Skills share a workspace within a run. Runs are isolated by default. The existing checkpoint retains a reference. |
| Executor | `skill.Executor` continues to interpret documents and execute workflows. The separate `skill/script.Executor` process interface can support remote sandboxes. |

The Agent depends on the `skill/script` interface. Applications choose the `skill/script/docker` implementation, which uses the official `github.com/moby/moby/client v0.6.2` SDK. Without `SkillOptions.ScriptExecutor`, the runtime never contacts Docker, creates a workspace or exposes script tools. The SDK is a Go module dependency. The host needs no Python installation.

### Files changed

```text
Add     skill/script/script.go                         Interfaces, results, error codes and approvals
Add     skill/script/script_test.go                    Registration and path validation
Add     skill/script/docker/config.go                  Defaults, image deduplication and shutdown
Add     skill/script/docker/engine.go                  Narrow SDK adapter
Add     skill/script/docker/execute.go                 Container execution and bounded output
Add     skill/script/docker/files.go                   Snapshots, workspaces and output checks
Add     skill/script/docker/open*.go                   Safe nonblocking file access by platform
Add     skill/script/docker/*_test.go                  Unit, security and live Docker tests
Add     skill_script.go / skill_script_test.go          Skill tool binding and resume integration
Update  skill.go / skill/catalog.go                    Optional executor, scope and binary resources
Update  agent.go / internal/runtime/react/react.go     Lifecycle and failure facts
Update  go.mod / go.sum                               Official SDK dependency
Add     examples/15-docker-skills/                     Example, Skill, scripts and Dockerfile
Update  README.md / README.zh-CN.md                    Getting started
Add     docs/docker-skill-scripts.md                   Architecture, API, configuration and security
Add     docs/superpowers/plans/2026-11-01-docker-scripts.md  Implementation and verification record
```

## Initialization

```go
import (
    "context"
    zhizhi "github.com/cocoyes/zhizhi-agent-runtime"
    "github.com/cocoyes/zhizhi-agent-runtime/skill"
    "github.com/cocoyes/zhizhi-agent-runtime/skill/script"
    dockerscript "github.com/cocoyes/zhizhi-agent-runtime/skill/script/docker"
)

ctx := context.Background()
catalog := skill.NewCatalog(skill.CatalogOptions{})
if _, err := catalog.LoadRoot(ctx, "/srv/audited-skills"); err != nil {
    return err
}
executor, err := dockerscript.New(ctx, dockerscript.Config{
    Enabled: true,
    Catalog: catalog,
    AutoPull: true,
    Image: "python:3.12-slim", // Approve a pinned version or digest in production.
    WorkspaceRoot: "/srv/agent-artifacts",
    Registrations: []script.Registration{{
        SkillID: "pdf-generator",
        Scripts: []script.EntryPoint{{Path: "scripts/generate.py"}},
        Files: []string{"templates/report.json"},
    }},
})
if err != nil { return err }
defer executor.Close(ctx)

agent, err := zhizhi.New(
    zhizhi.WithModel(model),
    zhizhi.WithSkillProvider(catalog, zhizhi.SkillOptions{
        ScriptExecutor: executor,
    }),
)
if err != nil { return err }
defer agent.Close(ctx)
```

`New` requires explicit `Enabled:true`. It configures the executor, approves files and pings Docker. It leaves the daemon untouched and does not force an image pull at startup. `AutoPull` defaults to false. The example enables it explicitly. The caller must close the shared Executor because `Agent.Close` leaves clients available to other Agents.

## Trust and approval

Trusted Go configuration supplies `Registration`. Neither SKILL.md nor the model can grant permissions. Registration pins SHA-256 hashes for the Skill body and every explicitly listed script and resource. Only these files enter the execution snapshot. Each Skill can select an approved Python image with `Registration.Image`. Trusted `Registration.Env` supplies environment variables without inheriting the host environment. Use `Registration.Fingerprint` to require a match with an externally reviewed Skill body.

File presence, Skill discovery and instructions in the body grant no execution rights. Reloading cannot approve new content. Update the registration and Executor to change trust. The first Docker implementation accepts only `.py` entry points. List additional Python modules and assets in `Files` or include them in the approved image. Each snapshot allows up to 256 registered paths and 32 MiB. The executor never processes requirements.txt automatically, runs pip install or executes model-generated commands.

Arguments are limited to 32 items, 4096 bytes each and 16 KiB total. NUL is forbidden. Apply business rules with `EntryPoint.ValidateArgs`. A validator requires a nonempty `Version`. Change it whenever validation changes so resume can detect policy drift. This example accepts no arguments.

```go
script.EntryPoint{
    Path: "scripts/hello.py", Version: "no-args-v1",
    ValidateArgs: func(args []string) error {
        if len(args) != 0 { return script.ErrPermission }
        return nil
    },
}
```

## Tools and results

Only the selected Skill's internal tools include `run_skill_script`. Request filters, middleware and Guard apply. Plans authorize access through `skills.invoke`. The script tool is unavailable as a global command.

### Example model arguments

```json
{
  "skill_id": "pdf-generator",
  "script_path": "scripts/generate.py",
  "args": ["--input", "/workspace/input/data.json", "--output", "/output/report.pdf"]
}
```

The Skill ID must match the active Skill and appear in the executor registry. Script paths must be canonical and relative. Absolute paths, `..`, backslashes, symbolic links and unapproved entries are rejected. Model arguments exclude image, Env, Workspace, Docker network and host mount paths. The executor invokes `python3 -B -u /skill/<approved-path> <args...>` directly without shell interpolation.

`script.Result` includes `success`, `code`, `exit_code`, `stdout`, `stderr`, `duration_ms`, `workspace_id` and `files`. Files expose only logical paths such as `output/report.pdf` and sizes. A nonzero exit is a known script failure with structured data for the model. Cancellation, infrastructure failures and limit violations return errors with partial results.

| Code | Meaning |
| --- | --- |
| `permission_denied` / `invalid_arguments` | Unapproved entry, invalid path or arguments, or ownership mismatch |
| `script_not_found` / `approval_drift` | Approved file missing or fingerprint changed |
| `docker_unavailable` | Docker connection or image inspection failure |
| `image_missing` / `image_pull_failed` | Missing local image with pulling disabled, or a failed pull |
| `script_failed` | Nonzero exit, including missing Python dependencies |
| `timeout` / `canceled` | Timeout or context cancellation |
| `resource_limit` | Confirmed resource termination such as OOM |
| `log_limit` / `workspace_limit` / `output_limit` | Log, file count or size limit exceeded |
| `container_error` / `cleanup_failed` | Container lifecycle or cleanup failure |
| `unsupported_host` | Missing Unix file safety primitives |

Sanitized backend error messages hide host paths and credentials from the model. Trusted callers can still inspect the chain with `errors.Is/As`.

## Executor interface

`script.Executor` includes `Fingerprint`, `CreateWorkspace`, `ValidateWorkspace`, `Execute`, `ReleaseWorkspace`, `OpenFile` and `Close`. A trusted host builds `script.Request` with the Skill ID, body fingerprint, entry point, arguments, owner-bound Workspace and an optional shorter Timeout. The interface is independent of ReAct and the plan scheduler.

The Agent creates a workspace on the first actual script call and reuses it for the task. Other tasks receive distinct unpredictable IDs. The existing checkpoint stores the reference. Resume checks ownership, the persistence marker and the executor policy fingerprint. The existing continuation preserves completed actions. Script tools declare non-idempotent writes and cannot retry automatically.

Approved local scripts require no additional human confirmation by default. To require it, set `SkillOptions.ScriptConfirmation: tool.ConfirmationAlways`. The existing confirmation protocol binds approval to exact arguments. Terminal runs release workspaces. Suspended runs retain them.

## Images, containers and limits

Each invocation verifies the Skill, entry point and file fingerprints, acquires a concurrency slot and task lock, copies approved files into a read-only snapshot, inspects the image and pulls it if needed. It creates a uniquely named container and **attaches output streams before startup**. It starts Python, monitors execution, collects results, forcibly removes that container and deletes the snapshot. No Python container remains running. Other containers and base images are untouched.

Only an explicit NotFound permits an image pull. Permission and connection failures surface separately. The Executor coalesces concurrent inspections and pulls for the same image and runs the exact inspected image ID. Trusted applications can prepare images with `EnsureImage(ctx, image)`.

| Config | Default |
| --- | --- |
| `Image` | `python:3.12-slim` |
| `AutoPull` | false, requires explicit opt-in |
| `MemoryMB` / `CPUs` | 384 MiB / 0.5 cores |
| `MaxParallel` / `PIDsLimit` | 1 / 64 |
| `Timeout` | 60 seconds including queuing, image preparation and execution |
| `ConnectTimeout` / `CleanupTimeout` | 5 seconds / 10 seconds |
| `NetworkEnabled` | false |
| `LogMaxBytes` | 1 MiB combined stdout and stderr |
| `WorkspaceMaxBytes` / `OutputMaxBytes` | 100 MiB / 50 MiB |
| `MaxFiles` | 128 entries including intermediate directories |
| `CleanupOnRelease` | false, retain output for the application |

The host controls these settings. `Request.Timeout` can only shorten the total timeout. Containers use nonzero host UID/GID values or 65532 for root. Defaults disable networking and swap, use a read-only root filesystem, drop all capabilities, enable no-new-privileges and init, and cap CPU, memory and PIDs. The 16 MiB `/tmp` tmpfs uses noexec, nosuid and nodev. Docker disk logging is disabled. Live attached streams bound stdout and stderr collection.

The only mounts are the approved read-only snapshot at `/skill`, task scratch space at `/workspace` and task outputs at `/output`. Project and host roots, the Docker socket and other task directories stay unmounted. The model cannot change these options.

## File retention and limitations

`WorkspaceRoot` is a trusted parent. The executor creates a private `.zhizhi-scripts` directory without changing existing parent permissions. If omitted, a dedicated temporary root is available through `executor.WorkspaceRoot()`. Bind sources must be visible to the Docker daemon. The first implementation targets local Linux Engine and macOS Docker Desktop. Hosts without Unix file safety primitives return `unsupported_host`. Implement the script interface for remote sandboxes. A remote daemon may lack local directories. Check UID mapping and bind permissions for rootless or user namespace deployments.

Cross-process resume requires the same `WorkspaceRoot`, registrations and resource policies. Each `New` creates its own default temporary root suitable for one process lifetime. Reuse a single Executor across Agents to coordinate concurrency and avoid creating clients per request.

The executor checks output and intermediate file sizes and entry counts every 50 ms and again at completion. Violations terminate execution and invalidate results. It rejects symlinks, hard links and special files and confines scans and reads using Go `os.Root`. **Monitoring cannot enforce a hard disk quota.** Rapid writes may briefly exceed the threshold. Use filesystem quotas or another sandbox for hard storage limits. Avoid running arbitrary malicious third-party Skills in Docker.

Outputs persist by default. Read them with `OpenFile(ctx, script.Workspace{ID: result.WorkspaceID, Owner: response.RunID}, file.Path)`, upload to OSS or S3 as needed, then call the Docker implementation's `DeleteWorkspace`. The base interface is independent of object storage. `CleanupOnRelease` deletes data at task termination, making files unavailable after the response.

`Close` cancels in-flight work, waits for cleanup and retries removal of containers left by this instance. Cleanup uses an independent Context so request cancellation cannot skip it. If Docker is unreachable, cleanup reports failure. Forced shutdown or permanent daemon loss may leave orphan containers labeled `io.zhizhi.skill-script` for operators to handle. The executor leaves other instances and application containers alone. Explicitly delete retained workspaces or configure cleanup.

Standard Docker restrictions alone cannot isolate malicious code. Docker API access grants extensive host privileges. Protect socket and TLS credentials and approve only reviewed images, scripts, resources and arguments.

## Verification and examples

Unit tests replace the SDK through `docker.Engine` and cover image errors, concurrent pulls, exit codes, logs, outputs, timeout, cancellation, path, link and ownership checks, and cleanup. Agent tests cover tool injection, approval resume and release across simple, streaming and complex plans.

```sh
go test ./skill/script/... ./skill . ./internal/runtime/react ./internal/runtime/exec
ZHIZHI_DOCKER_TEST=1 go test ./skill/script/docker -run TestDockerIntegration -v
go run ./examples/15-docker-skills
```

Live tests are opt-in and skip when the Engine is unreachable. A skip provides no evidence of container execution. The example uses a deterministic model for complete tool calling without host Python or an LLM API key. Change `WithModel` for a live LLM. The sample Dockerfile builds reportlab, openpyxl and Pillow into the image once.

See the [Moby Go SDK](https://pkg.go.dev/github.com/moby/moby/client@v0.6.2) and [Docker resource constraints](https://docs.docker.com/engine/containers/resource_constraints/) for SDK and container settings.
