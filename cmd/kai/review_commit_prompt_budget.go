package main

import (
	"os"
	"strconv"
	"strings"
)

// 0, the default, is off; the review's loops all copy the main finder's options.
func rcMaxPromptTokens() int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("KAI_REVIEW_MAX_PROMPT_TOKENS")))
	if err != nil {
		return 0
	}
	return max(n, 0)
}
