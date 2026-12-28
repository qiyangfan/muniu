package quotakind_test

import (
	"testing"

	"github.com/solvela/muniu/internal/quotakind"
)

func TestLookup返回完整且稳定的额度源定义(t *testing.T) {
	want := []quotakind.Definition{
		{Kind: "none", Mode: quotakind.ModeNone},
		{Kind: "claude-oauth", Mode: quotakind.ModePassive, SubscriptionCooldown: true},
		{Kind: "glm-plan", Mode: quotakind.ModePerKey},
		{Kind: "minimax-plan", Mode: quotakind.ModePerKey},
		{Kind: "mimo-plan", Mode: quotakind.ModePerKey},
		{Kind: "opencode-go", Mode: quotakind.ModePerKey},
		{Kind: "volc-ark", Mode: quotakind.ModeAccount},
	}
	for _, expected := range want {
		got, ok := quotakind.Lookup(expected.Kind)
		if !ok || got != expected {
			t.Errorf("Lookup(%q) = %+v, %t; want %+v, true", expected.Kind, got, ok, expected)
		}
	}
	if got := quotakind.Declaration(); got != "none|claude-oauth|glm-plan|minimax-plan|mimo-plan|opencode-go|volc-ark" {
		t.Fatalf("额度源声明文案不符: %q", got)
	}
}

func TestLookup未知额度源返回未找到(t *testing.T) {
	if def, ok := quotakind.Lookup("future-source"); ok || def != (quotakind.Definition{}) {
		t.Fatalf("未知来源应返回零值和 false: %+v %t", def, ok)
	}
}
