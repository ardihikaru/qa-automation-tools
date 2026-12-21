package ai

import "testing"

func TestEnvDefaultChainAppendsFallbacksAfterThePrimary(t *testing.T) {
	got := EnvDefaultChain("claude-ardi", "m", " claude-lucky, ,claude-ardi,claude-lucky")
	if len(got) != 2 || got[0].Provider != "claude-ardi" || got[0].HeavyModel != "m" || got[1].Provider != "claude-lucky" {
		t.Fatalf("chain = %+v, want claude-ardi then claude-lucky", got)
	}
	if got[1].HeavyModel != "" || len(got[1].FallbackOn) != 2 {
		t.Errorf("fallback step = %+v, want no model and quota+unavailable", got[1])
	}
	if only := EnvDefaultChain("claude-ardi", "", ""); len(only) != 1 {
		t.Errorf("empty fallbacks gave %d steps, want 1", len(only))
	}
}
