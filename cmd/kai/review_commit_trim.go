package main

import (
	"os"
	"strconv"
	"strings"
)

// 0, the default, is off; the review's loops all copy the main finder's options.
func rcTrimAboveTokens() int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("KAI_REVIEW_TRIM_ABOVE_TOKENS")))
	if err != nil {
		return 0
	}
	return max(n, 0)
}
