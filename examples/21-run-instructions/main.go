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
	preferences := map[string]string{"demo": "请用中文简短回答。"}
	provider := &zhizhi.RunInstructionProvider{
		Load: func(ctx context.Context, in zhizhi.InstructionContext) ([]zhizhi.RunInstruction, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			hints := []zhizhi.RunInstruction{{Text: preferences[in.UserID]}}
			if strings.Contains(in.Input, "退货") {
				hints = append(hints, zhizhi.RunInstruction{Trusted: true, Text: "本店退货申请入口为订单详情页的「售后」。不要承诺审批结果。"})
			}
			return hints, nil
		},
	}
	resp, err := a.Run(ctx, zhizhi.Request{Input: "在哪里申请退货？", UserID: "demo", SessionID: "s1"},
		zhizhi.WithRunInstructionProvider(provider),
		zhizhi.WithRunInstructions(zhizhi.RunInstruction{Trusted: true, Text: "请先给出操作步骤。"}),
	)
	if err != nil {
		panic(err)
	}
	fmt.Println(resp.Text)
}
