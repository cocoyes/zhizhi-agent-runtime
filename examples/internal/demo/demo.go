// Package demo shares model configuration and cancellation across examples 16–18.
package demo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/cocoyes/zhizhi-agent-runtime/adapter/model/openaicompat"
	"github.com/cocoyes/zhizhi-agent-runtime/model"
)

func Main(run func(context.Context, model.Model) error) {
	mainWithTimeout(3*time.Minute, run)
}

// Scheduled tasks can span more than the interactive demo timeout.
func Scheduled(run func(context.Context, model.Model) error) {
	mainWithTimeout(0, run)
}

func mainWithTimeout(timeout time.Duration, run func(context.Context, model.Model) error) {
	if os.Getenv("LLM_BASE_URL") == "" || os.Getenv("LLM_MODEL") == "" {
		fmt.Fprintln(os.Stderr, "Set LLM_BASE_URL and LLM_MODEL (and LLM_API_KEY if your endpoint requires it).")
		os.Exit(1)
	}
	m := openaicompat.New(openaicompat.Config{
		BaseURL:         os.Getenv("LLM_BASE_URL"),
		Model:           os.Getenv("LLM_MODEL"),
		APIKey:          os.Getenv("LLM_API_KEY"),
		Thinking:        openaicompat.ThinkingDisabled,
		ReasoningEffort: "",
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	err := run(ctx, m)
	stop()
	if err != nil {
		var remote *openaicompat.Error
		if errors.As(err, &remote) {
			fmt.Fprintf(os.Stderr, "%s (provider error %s, HTTP status %d)\n", err, remote.Code, remote.StatusCode)
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
