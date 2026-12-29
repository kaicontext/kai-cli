package main

import (
	"context"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

// A judge that does not answer must not hold up the review: the collector
// gives up after the wait it was given and leaves the criteria out. The clock
// is synctest's, so the hour below costs no real time, and a collector with no
// limit fails the test instead of hanging it.
func TestSlowIssueJudgeDoesNotBlockTheReview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The judge ignores its context, so only the collector's own wait can
		// end the wait for it. It answers after an hour, or when the test ends.
		release := make(chan struct{})
		defer close(release)
		ask := func(context.Context, string) (string, error) {
			select {
			case <-release:
			case <-time.After(time.Hour):
			}
			return "", nil
		}
		linked := &rcLinkedIssues{Issues: []rcLinkedIssue{{
			Number: 1, Title: "slow",
			Criteria: []rcLinkedCriterion{{Key: "c1", Kind: rcCriterionReview, Text: "works"}},
		}}}
		const wait = 90 * time.Second

		collect := rcStartIssueCriteria(context.Background(), linked, rcSeenChange("diff"), ask, io.Discard)
		started := time.Now()
		report := collect(wait)

		if waited := time.Since(started); waited != wait {
			t.Errorf("the review waited %s for a judge that had not answered, want %s", waited, wait)
		}
		if report != nil {
			t.Errorf("report = %+v, want none", report)
		}
	})
}
