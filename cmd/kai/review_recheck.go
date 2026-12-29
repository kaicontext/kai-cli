package main

// kai review-recheck: run the fact-check again on a saved review's exact input.
//
// The benchmark's question is how much of the run-to-run spread in findings
// comes from the check itself. review-replay (review_replay.go) re-runs only
// ranking and the publish gate; this re-runs the check, N times, on the input
// a review saved with KAI_REVIEW_SAVE_CHECK_INPUT=1 (review_commit_checkinput.go):
// the same draft, the same evidence, the same model and effort. Every
// allegation's verdict from each run is printed beside the one the review
// recorded, so a flip is an allegation whose verdict differs between runs on
// identical input. Hidden: it is a measurement tool, not a product feature.
//
// The check reads the reviewed commit with kai_view and kai_grep, so run this
// inside a clone of the reviewed repository that has the commit. Without it
// the check would see less than it did, and the command refuses unless
// --no-repo says that is intended.
//
// With KAI_REVIEW_TRACE=1 each run also records what a review's bundle
// records for the check (review_recheck_trace.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/kaicontext/kai-engine/provider"
	"github.com/spf13/cobra"
)

var (
	recheckRecord string
	recheckTimes  int
	recheckModel  string
	recheckEffort string
	recheckNoRepo bool
)

var reviewRecheckCmd = &cobra.Command{
	Use:    "review-recheck",
	Short:  "Re-run the fact-check on a saved review's exact input (benchmark tool)",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE:   runReviewRecheck,
}

func init() {
	reviewRecheckCmd.Flags().StringVar(&recheckRecord, "record", "", "a saved review JSON written with KAI_REVIEW_SAVE_CHECK_INPUT=1")
	reviewRecheckCmd.Flags().IntVar(&recheckTimes, "times", 3, "how many times to run the check")
	reviewRecheckCmd.Flags().StringVar(&recheckModel, "model", "", "check with this model instead of the saved one")
	reviewRecheckCmd.Flags().StringVar(&recheckEffort, "effort", "", "reasoning effort instead of the saved one: minimal, low, medium, high or off")
	reviewRecheckCmd.Flags().BoolVar(&recheckNoRepo, "no-repo", false, "check without repository lookups when the commit is not available here")
	rootCmd.AddCommand(reviewRecheckCmd)
}

type rcRecheckRecord struct {
	Challenge *rcChallengeResult `json:"challenge"`
}

// rcRecheckVerdict is one allegation's verdict in one check.
type rcRecheckVerdict struct {
	ID     int    `json:"id"`
	Issue  string `json:"issue,omitempty"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type rcRecheckRun struct {
	Seconds     float64            `json:"seconds"`
	Error       string             `json:"error,omitempty"`
	Allegations []rcRecheckVerdict `json:"allegations,omitempty"`
	// Challenge and Calls are the run's check and model calls as a review's
	// bundle carries them, only with KAI_REVIEW_TRACE=1
	// (review_recheck_trace.go). A run that failed has calls but no
	// challenge.
	Challenge *rcChallengeResult `json:"challenge,omitempty"`
	Calls     []rcModelCall      `json:"calls,omitempty"`
}

type rcRecheckOut struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
	Repo   bool   `json:"repo"`
	// Original is the check's verdict as the review recorded it, before the
	// selection step withheld anything.
	Original []rcRecheckVerdict `json:"original"`
	Runs     []rcRecheckRun     `json:"runs"`
	// Flipped counts the allegations whose verdict was not the same in the
	// original and every run that answered.
	Flipped int `json:"flipped"`
}

// rcCheckVerdicts is each allegation's verdict from the check, undoing the
// selection step: a defect it withheld was supported by the check.
func rcCheckVerdicts(res *rcChallengeResult) []rcRecheckVerdict {
	out := []rcRecheckVerdict{}
	for _, a := range res.Allegations {
		status, reason := a.Status, a.Reason
		if status == rcStatusRefuted && strings.HasPrefix(reason, rcSelectionSkipPrefix) {
			status, reason = rcStatusSupported, ""
		}
		out = append(out, rcRecheckVerdict{ID: a.ID, Issue: a.Issue, Status: status, Reason: reason})
	}
	return out
}

// rcCountFlips counts the allegations, by id, whose verdict differs anywhere
// across original and the runs that answered.
func rcCountFlips(original []rcRecheckVerdict, runs []rcRecheckRun) int {
	seen := map[int]string{}
	flipped := map[int]bool{}
	note := func(vs []rcRecheckVerdict) {
		for _, v := range vs {
			if s, ok := seen[v.ID]; ok && s != v.Status {
				flipped[v.ID] = true
			} else if !ok {
				seen[v.ID] = v.Status
			}
		}
	}
	note(original)
	for _, r := range runs {
		if r.Error == "" {
			note(r.Allegations)
		}
	}
	return len(flipped)
}

// rcRecheckProfile makes the check run on model and effort, whatever profile
// is loaded. Both gate stages get it: without the repository the check is
// labelled the fast pass's.
func rcRecheckProfile(model, effort string) {
	if effort == "" {
		effort = rcEffortOff
	}
	s := rcStageSetting{Model: model, Effort: effort}
	rcActiveProfile = &rcReviewProfile{Source: "review-recheck", Stages: map[string]rcStageSetting{rcStageFactcheck: s, rcStageQuickFactcheck: s}}
}

// rcRecheckOnce runs the check once on in, as the review ran it, and applies
// the sweep's withholding the review applied after it. repo, when not nil,
// gives the check the reviewed commit to look up. trace and callLog record
// the run (review_recheck_trace.go); nil records nothing.
func rcRecheckOnce(ctx context.Context, prov provider.Provider, model string, in *rcCheckInput, repo *rcRepo, trace *rcTrace, callLog *rcCallLog) (*rcChallengeResult, error) {
	ctx = rcWithRepo(ctx, repo)
	trace.proposeDraft(rcRecheckFinder, "", rcIssuesOf(in.Draft), false)
	res, err := rcChallengeReviewWith(ctx, prov, model, in.Draft, in.Sources, in.Extra, nil, nil, trace, callLog)
	if err != nil {
		return nil, err
	}
	rcWithholdUnsettledSweep(res, in.SweepIssues)
	trace.annotate(res, nil)
	trace.finish(res)
	trace.nameCalls(callLog, res)
	return res, nil
}

// rcRecheck runs the check times on the saved input; repo says to give it the
// reviewed commit to look up, and setting what each run records.
func rcRecheck(ctx context.Context, prov provider.Provider, rec *rcRecheckRecord, model, effort string, times int, repo bool, setting rcTraceSetting) rcRecheckOut {
	in := rec.Challenge.CheckInput
	rcRecheckProfile(model, effort)
	var checkRepo *rcRepo
	if repo && in.Hash != "" {
		checkRepo = &rcRepo{hash: in.Hash, changed: in.Changed}
	}
	out := rcRecheckOut{Model: model, Effort: effort, Repo: checkRepo != nil, Original: rcCheckVerdicts(rec.Challenge)}
	for i := 0; i < times; i++ {
		trace, callLog := newRcRecheckRecorders(setting, checkRepo)
		start := time.Now()
		res, err := rcRecheckOnce(ctx, prov, model, in, checkRepo, trace, callLog)
		run := rcRecheckRun{Seconds: time.Since(start).Round(100 * time.Millisecond).Seconds(), Calls: callLog.calls()}
		if err != nil {
			run.Error = err.Error()
		} else {
			run.Allegations = rcCheckVerdicts(res)
			if trace != nil {
				run.Challenge = res
			}
		}
		fmt.Fprintf(os.Stderr, "  recheck %d/%d: %.1fs %s\n", i+1, times, run.Seconds, run.Error)
		out.Runs = append(out.Runs, run)
	}
	out.Flipped = rcCountFlips(out.Original, out.Runs)
	return out
}

func runReviewRecheck(cmd *cobra.Command, _ []string) error {
	raw, err := os.ReadFile(recheckRecord)
	if err != nil {
		return err
	}
	var rec rcRecheckRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return fmt.Errorf("reading %s: %w", recheckRecord, err)
	}
	if rec.Challenge == nil || rec.Challenge.CheckInput == nil {
		return fmt.Errorf("%s has no challenge.checkInput: review it with KAI_REVIEW_SAVE_CHECK_INPUT=1", recheckRecord)
	}
	in := rec.Challenge.CheckInput
	if in.Sandbox {
		return fmt.Errorf("%s was checked with a shell sandbox, which a recheck does not have", recheckRecord)
	}
	if recheckTimes < 1 {
		return fmt.Errorf("--times must be at least 1")
	}
	model, effort := in.Model, in.Effort
	if recheckModel != "" {
		model = recheckModel
	}
	if recheckEffort != "" {
		effort = recheckEffort
		if effort == rcEffortOff {
			effort = ""
		}
	}
	repo := in.Hash != "" && !recheckNoRepo
	if repo {
		if err := exec.Command("git", "cat-file", "-e", in.Hash+"^{commit}").Run(); err != nil {
			return fmt.Errorf("commit %s is not in this repository: run inside a clone that has it, or pass --no-repo", in.Hash)
		}
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	prov, _, _, perr := rcReviewProvider()
	if perr != nil {
		return perr
	}
	if prov == nil {
		return fmt.Errorf("no model provider: log in with kai first")
	}
	out := rcRecheck(ctx, prov, &rec, model, effort, recheckTimes, repo, rcTraceSettingFromEnv())
	return json.NewEncoder(os.Stdout).Encode(out)
}
