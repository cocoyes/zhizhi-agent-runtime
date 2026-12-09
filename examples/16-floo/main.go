package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	zhizhi "github.com/cocoyes/zhizhi-agent-runtime"
	"github.com/cocoyes/zhizhi-agent-runtime/adapter/model/openaicompat"
	"github.com/cocoyes/zhizhi-agent-runtime/mcp"
	"github.com/cocoyes/zhizhi-agent-runtime/tool"
)

const flooEndpoint = "https://api.getfloo.com/mcp"
const defaultRequest = "List my Floo apps and tell me the status of the most recent deploy for one of them."

const flooDescription = "Floo: build and run production web apps with your agent: hosting, Postgres, auth, scheduled jobs and storage, managed through MCP. Use it to list organizations and apps, create an app, plan and inspect deploys, read logs, and set environment variables for an app the user owns."

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := run(ctx, os.Getenv, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, getenv func(string) string, args []string, out io.Writer) error {
	if getenv("LLM_BASE_URL") == "" || getenv("LLM_MODEL") == "" {
		return fmt.Errorf("set LLM_BASE_URL and LLM_MODEL (and LLM_API_KEY if your model endpoint requires it)")
	}
	if getenv("FLOO_KEY") == "" {
		return fmt.Errorf("set FLOO_KEY to your Floo API key (see https://getfloo.com/docs/guides/mcp)")
	}
	endpoint := getenv("FLOO_MCP_URL")
	if endpoint == "" {
		endpoint = flooEndpoint
	}
	// Floo hosts production apps, so its tools are not all read-only.
	// Reads are safe and retryable; writes get explicit policies below and
	// any undeclared tool falls back to the conservative default, which
	// requires confirmation.
	readOnly := mcp.ToolPolicy{SideEffect: tool.SideEffectRead, Idempotency: tool.IdempotencySafe, Retryable: true, RiskLevel: tool.RiskLow, Confirmation: tool.ConfirmationNever}
	writeIdempotent := mcp.ToolPolicy{SideEffect: tool.SideEffectWriteIdempotent, Idempotency: tool.IdempotencyIdempotent, Retryable: false, RiskLevel: tool.RiskHigh, Confirmation: tool.ConfirmationAlways}
	writeNonIdempotent := mcp.ToolPolicy{SideEffect: tool.SideEffectWriteNonIdempotent, Idempotency: tool.IdempotencyNonIdempotent, Retryable: false, RiskLevel: tool.RiskHigh, Confirmation: tool.ConfirmationAlways}
	defaultPolicy := writeNonIdempotent
	capabilities, err := mcp.NewCapabilityProvider(mcp.Config{
		ID: "floo", Name: "floo",
		Description:       flooDescription,
		Endpoint:          endpoint, Transport: mcp.TransportStreamableHTTP,
		Headers:           map[string]string{"Authorization": "Bearer " + getenv("FLOO_KEY"), "User-Agent": "zhizhi-agent-runtime/" + zhizhi.Version},
		AllowTools:        []string{"list_orgs", "list_apps", "create_app", "plan_deploy", "list_deploys", "get_logs", "set_env_var"},
		DefaultToolPolicy: &defaultPolicy,
		ToolPolicies: map[string]mcp.ToolPolicy{
			"list_orgs": readOnly, "list_apps": readOnly, "plan_deploy": readOnly,
			"list_deploys": readOnly, "get_logs": readOnly,
			"set_env_var": writeIdempotent, "create_app": writeNonIdempotent,
		},
		Required: true,
	})
	if err != nil {
		return err
	}
	defer capabilities.Close()
	modelClient := openaicompat.New(openaicompat.Config{
		BaseURL: getenv("LLM_BASE_URL"), APIKey: getenv("LLM_API_KEY"), Model: getenv("LLM_MODEL"),
		Thinking: getenv("LLM_THINKING"), ReasoningEffort: getenv("LLM_REASONING_EFFORT"),
	})
	agent, err := zhizhi.New(zhizhi.WithModel(modelClient), zhizhi.WithMCPCapabilityProvider(capabilities))
	if err != nil {
		return err
	}
	defer agent.Close(context.Background())
	request := defaultRequest
	if len(args) > 0 {
		request = strings.Join(args, " ")
	}
	mode := zhizhi.RunModeAgentSimple
	response, err := agent.Run(ctx, zhizhi.Request{Input: request, Mode: &mode})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, response.Text)
	return err
}
