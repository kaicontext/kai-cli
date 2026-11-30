package main

import "testing"

func TestMaxPromptTokensFromEnv(t *testing.T) {
	for v, want := range map[string]int{"": 0, "60000": 60_000, " 60000 ": 60_000, "0": 0, "-1": 0, "60k": 0} {
		t.Setenv("KAI_REVIEW_MAX_PROMPT_TOKENS", v)
		if got := rcMaxPromptTokens(); got != want {
			t.Errorf("KAI_REVIEW_MAX_PROMPT_TOKENS=%q: got %d, want %d", v, got, want)
		}
	}
}
