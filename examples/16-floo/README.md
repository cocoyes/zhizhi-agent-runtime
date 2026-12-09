# Floo MCP example

Run an agent that can deploy and manage production web apps through the
runtime's lazy MCP capability selection. This separate example connects to
[Floo](https://getfloo.com/docs/guides/mcp) over Streamable HTTP. The model
first sees the server's capability description; only a selected server
connects and loads tools.

Floo is a platform that runs agents' web apps in production: hosting,
Postgres, sign-in for people and agents, scheduled jobs, file storage,
secrets, and logs. Its MCP server is remote at `https://api.getfloo.com/mcp`
and authenticates with a Floo API key sent as an `Authorization: Bearer`
header (OAuth is also supported by the server; this example uses the key).

From the repository root, configure an OpenAI-compatible endpoint and your
Floo API key:

```bash
export LLM_BASE_URL="https://your-provider.example/v1"
export LLM_API_KEY="your-api-key"
export LLM_MODEL="your-model"
export FLOO_KEY="your-floo-api-key"
go run ./examples/16-floo
```

Or supply your own request:

```bash
go run ./examples/16-floo "Create a Floo app for my notes service and plan its first deploy."
```

`FLOO_MCP_URL` optionally overrides `https://api.getfloo.com/mcp`, for
example when testing against a local MCP fixture. The example never logs
the key; it is only sent in the `Authorization` header to the Floo endpoint.

Only `list_orgs`, `list_apps`, `create_app`, `plan_deploy`, `list_deploys`,
`get_logs`, and `set_env_var` are allowed. Unlike the read-only examples,
Floo's write tools are declared as writes: `set_env_var` is an idempotent
write and `create_app` is a non-idempotent write, both high risk and always
requiring confirmation, and any undeclared tool falls back to that same
conservative default policy. The read tools are read-only, safe, and
retryable. A selected server's connection failure fails the run rather
than silently dropping it. The run has a two-minute deadline and supports
Ctrl+C cancellation.

Running this example is opt-in; it doesn't change runtime defaults or the
existing MCP examples.
