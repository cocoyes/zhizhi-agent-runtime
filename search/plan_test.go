package search

import (
	"testing"

	"github.com/cocoyes/zhizhi-agent-runtime/model"
)

func TestDecodePlan(t *testing.T) {
	fenced := "```json\n" + `{"queries":[{"query":"official schedule"}]}` + "\n```"
	queries, reason := decodePlan(&model.ModelOutput{Text: fenced})
	if reason != "" || len(queries) != 1 || queries[0].Query != "official schedule" {
		t.Fatalf("wrapped plan: %+v, %s", queries, reason)
	}
	if _, reason := decodePlan(&model.ModelOutput{Text: `{"queries":[]}`}); reason != "" {
		t.Fatal("an explicit stop is valid")
	}
	for _, text := range []string{"", "invalid", `{}`, `{"queries":["untyped"]}`} {
		if _, reason := decodePlan(&model.ModelOutput{Text: text}); reason == "" {
			t.Errorf("missing diagnostic for %q", text)
		}
	}
}
