package main

// kai review-trace: read what each stage did to each finding of a saved
// review.
//
// A review run with KAI_REVIEW_TRACE=1 keeps in its bundle every finder
// bullet's history (challenge.trace, review_commit_history.go), each
// allegation's stage record (review_commit_trace.go) and every model call
// (calls, review_commit_calls.go). This prints them as text: the code a
// bullet cites, the finder's words, each stage's decision and reason, and
// the calls with their numbers. It reads only the local bundle, such as one downloaded
// from the benchmark's bucket: no server, no model. Hidden: it is a
// measurement tool, not a product feature.
//
// It also reads the output of kai review-recheck run with KAI_REVIEW_TRACE=1
// (review_recheck_trace.go): --run picks one run's check.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

var (
	traceRecord    string
	traceID        int
	traceCandidate string
	traceStage     string
	traceCalls     bool
	traceRun       int
)

var reviewTraceCmd = &cobra.Command{
	Use:    "review-trace",
	Short:  "Show what each stage did to each finding of a saved review (benchmark tool)",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE:   runReviewTrace,
}

func init() {
	reviewTraceCmd.Flags().StringVar(&traceRecord, "record", "", "a saved review JSON, or a review-recheck's output, written with KAI_REVIEW_TRACE=1")
	reviewTraceCmd.Flags().IntVar(&traceID, "id", 0, "show one allegation's history, with the candidates merged into it")
	reviewTraceCmd.Flags().StringVar(&traceCandidate, "candidate", "", "show one candidate's history, such as main-3 or sweep-c4-2")
	reviewTraceCmd.Flags().StringVar(&traceStage, "stage", "", "list the candidates whose history ends at this stage, one line each (published, parser, merged, no_draft, speculative, fact_check, withheld, rank, gate, grouped; supported in a recheck)")
	reviewTraceCmd.Flags().BoolVar(&traceCalls, "calls", false, "list every model call, one line each, with its numbers, candidates and lookups")
	reviewTraceCmd.Flags().IntVar(&traceRun, "run", 0, "in a review-recheck's output, the run to read, from 1")
	rootCmd.AddCommand(reviewTraceCmd)
}

// rcTraceQuery is what to show: one allegation, one candidate, the
// candidates that end at one stage, the model calls, or (all empty) a
// summary. Run is the run of a review-recheck's output to show it of, from 1.
type rcTraceQuery struct {
	ID        int
	Candidate string
	Stage     string
	Calls     bool
	Run       int
}

func runReviewTrace(cmd *cobra.Command, _ []string) error {
	query := rcTraceQuery{ID: traceID, Candidate: traceCandidate, Stage: traceStage, Calls: traceCalls, Run: traceRun}
	return rcShowTrace(cmd.OutOrStdout(), traceRecord, query)
}

// rcShowTrace reads the bundle at path and prints what query asks for.
func rcShowTrace(w io.Writer, path string, query rcTraceQuery) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var rec struct {
		Challenge *rcChallengeResult `json:"challenge"`
		Calls     []rcModelCall      `json:"calls"`
		// Runs are a review-recheck's (review_recheck.go).
		Runs []rcRecheckRun `json:"runs"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if rec.Runs == nil {
		if query.Run != 0 {
			return fmt.Errorf("%s is not a review-recheck's output: --run is for one", path)
		}
		if rec.Challenge == nil || len(rec.Challenge.Trace) == 0 {
			return fmt.Errorf("%s has no challenge.trace: review it with KAI_REVIEW_TRACE=1", path)
		}
		return rcPrintTrace(w, rec.Challenge, rec.Calls, query)
	}
	if query.Run < 1 || query.Run > len(rec.Runs) {
		return fmt.Errorf("%s is a review-recheck's output: give --run 1 to %d", path, len(rec.Runs))
	}
	run := rec.Runs[query.Run-1]
	switch {
	case run.Error != "" && query.Calls:
		// A failed run's calls say why it failed.
		return rcPrintTrace(w, &rcChallengeResult{}, run.Calls, query)
	case run.Error != "":
		return fmt.Errorf("run %d failed: %s", query.Run, run.Error)
	case run.Challenge == nil || len(run.Challenge.Trace) == 0:
		return fmt.Errorf("run %d of %s has no trace: recheck with KAI_REVIEW_TRACE=1", query.Run, path)
	}
	return rcPrintTrace(w, run.Challenge, run.Calls, query)
}

// rcPrintTrace prints what query asks for from a traced challenge record and
// the review's model calls.
func rcPrintTrace(w io.Writer, res *rcChallengeResult, calls []rcModelCall, query rcTraceQuery) error {
	asked := 0
	for _, set := range []bool{query.ID != 0, query.Candidate != "", query.Stage != "", query.Calls} {
		if set {
			asked++
		}
	}
	if asked > 1 {
		return fmt.Errorf("give one of --id, --candidate, --stage and --calls")
	}
	callByID := map[int]rcModelCall{}
	for _, call := range calls {
		callByID[call.ID] = call
	}
	byID := map[string]rcCandidateTrace{}
	for _, candidate := range res.Trace {
		byID[candidate.ID] = candidate
	}
	switch {
	case query.ID != 0:
		for _, allegation := range res.Allegations {
			if allegation.ID == query.ID {
				rcPrintAllegation(w, allegation, byID, callByID)
				return nil
			}
		}
		return fmt.Errorf("no allegation %d", query.ID)
	case query.Calls:
		if len(calls) == 0 {
			fmt.Fprintln(w, "the bundle has no calls: review it with KAI_REVIEW_TRACE=1")
			return nil
		}
		for _, call := range calls {
			fmt.Fprintln(w, rcCallLine(call))
			for _, lookup := range call.Lookups {
				fmt.Fprintf(w, "       lookup: %s %s\n", lookup.Tool, rcOneLine(lookup.Input, 140))
			}
		}
		return nil
	case query.Candidate != "":
		candidate, ok := byID[query.Candidate]
		if !ok {
			return fmt.Errorf("no candidate %q", query.Candidate)
		}
		rcPrintHistory(w, candidate)
		return nil
	case query.Stage != "":
		listed := 0
		for _, candidate := range res.Trace {
			if candidate.End == query.Stage {
				fmt.Fprintln(w, rcTraceLine(candidate))
				listed++
			}
		}
		if listed == 0 {
			fmt.Fprintf(w, "no candidate ends at %q\n", query.Stage)
		}
		return nil
	}
	rcPrintTraceSummary(w, res, calls)
	return nil
}

// rcPrintTraceSummary prints the accounting, where the candidates end, and
// each allegation with its candidates.
func rcPrintTraceSummary(w io.Writer, res *rcChallengeResult, calls []rcModelCall) {
	if acc := res.TraceAccounting; acc != nil {
		verdict := "adds up"
		if !acc.OK {
			verdict = "does NOT add up: " + rcAccountingProblem(*acc)
		}
		fmt.Fprintf(w, "%d candidates, %d allegations; the accounting %s\n", acc.Proposed, acc.AllegationsInReview, verdict)
		fmt.Fprintf(w, "  proposed %d = dropped by a parser %d + merged %d + never in a draft %d + allegations %d\n",
			acc.Proposed, acc.DroppedByParser, acc.Merged, acc.NoDraft, acc.Allegations)
	}
	ends := map[string]int{}
	for _, candidate := range res.Trace {
		ends[candidate.End]++
	}
	stages := make([]string, 0, len(ends))
	for stage := range ends {
		stages = append(stages, stage)
	}
	sort.Strings(stages)
	fmt.Fprintln(w, "\nwhere the candidates end:")
	for _, stage := range stages {
		fmt.Fprintf(w, "  %-12s %d\n", stage, ends[stage])
	}
	if len(calls) > 0 {
		tokensIn, tokensOut, reasoning, cost := 0, 0, 0, 0.0
		for _, call := range calls {
			tokensIn, tokensOut, reasoning, cost = tokensIn+call.TokensIn, tokensOut+call.TokensOut, reasoning+call.ReasoningTokens, cost+call.CostUSD
		}
		fmt.Fprintf(w, "\n%d model calls: %d tokens in, %d out (%d reasoning), $%.4f\n", len(calls), tokensIn, tokensOut, reasoning, cost)
	}
	fmt.Fprintln(w, "\nallegations:")
	for _, allegation := range res.Allegations {
		fmt.Fprintf(w, "  %3d  %-10s %s\n       candidates: %s\n", allegation.ID, allegation.Status, rcOneLine(allegation.Issue, 110), strings.Join(allegation.Candidates, ", "))
	}
}

// rcPrintAllegation prints an allegation, the calls that checked it with
// their lookups, then the history of each of its candidates, the one it was
// checked as first.
func rcPrintAllegation(w io.Writer, allegation rcAllegationResult, candidates map[string]rcCandidateTrace, calls map[int]rcModelCall) {
	fmt.Fprintf(w, "allegation %d · %s\n", allegation.ID, allegation.Status)
	fmt.Fprintf(w, "  issue:  %s\n", allegation.Issue)
	if allegation.Reason != "" {
		fmt.Fprintf(w, "  reason: %s\n", allegation.Reason)
	}
	if allegation.CheckVerdict != "" {
		fmt.Fprintf(w, "  check:  %s — %s\n", allegation.CheckVerdict, allegation.CheckReason)
	}
	if allegation.CheckBatches > 0 {
		fmt.Fprintf(w, "  batch:  %d of %d\n", allegation.CheckBatch, allegation.CheckBatches)
	}
	for _, id := range allegation.CheckCalls {
		call, ok := calls[id]
		if !ok {
			continue
		}
		fmt.Fprintf(w, "  checked by %s\n", rcCallLine(call))
		for _, lookup := range call.Lookups {
			fmt.Fprintf(w, "    lookup: %s %s\n", lookup.Tool, rcOneLine(lookup.Input, 140))
		}
	}
	fmt.Fprintf(w, "  candidates: %s\n", strings.Join(allegation.Candidates, ", "))
	for _, id := range allegation.Candidates {
		if candidate, ok := candidates[id]; ok {
			fmt.Fprintln(w)
			rcPrintHistory(w, candidate)
		}
	}
}

// rcCallLine is one model call on one line: its id, stage, model and
// effort, why it was sent, its time, tokens and cost, how it ended, and the
// candidates it was about.
func rcCallLine(call rcModelCall) string {
	line := fmt.Sprintf("#%-3d %-14s %-30s effort %-6s", call.ID, call.Stage, call.Model, call.Effort)
	if call.Attempt != "" && call.Attempt != rcAttemptFirst {
		line += " " + call.Attempt
		if call.FallbackFrom != "" {
			line += " for " + call.FallbackFrom
		}
	}
	line += fmt.Sprintf(" · %.1fs · %d in, %d out, %d reasoning", float64(call.Ms)/1000, call.TokensIn, call.TokensOut, call.ReasoningTokens)
	if call.ThinkingChars > 0 {
		line += fmt.Sprintf(" (%d chars of thinking)", call.ThinkingChars)
	}
	if call.CostUSD > 0 {
		line += fmt.Sprintf(" · $%.4f", call.CostUSD)
	}
	if call.Kind == rcCallAgent {
		line += fmt.Sprintf(" · %d turns, %d retries", len(call.Turns), call.Retries)
	}
	line += " · " + call.FinishReason
	if call.CutOff {
		line += " (cut off)"
	}
	if call.Error != "" {
		line += " · error: " + rcOneLine(call.Error, 80)
	}
	if len(call.Candidates) > 0 {
		line += " · " + strings.Join(call.Candidates, ", ")
	}
	return line
}

// rcTraceLine is one candidate on one line: its id, finder, allegation, the
// bullet as proposed, and its last event.
func rcTraceLine(candidate rcCandidateTrace) string {
	proposed, last := "", ""
	if len(candidate.Events) > 0 {
		proposed, last = candidate.Events[0].After, candidate.Events[len(candidate.Events)-1].Action
	}
	allegation := "-"
	if candidate.Allegation != 0 {
		allegation = fmt.Sprintf("#%d", candidate.Allegation)
	}
	return fmt.Sprintf("%-14s %-12s %-4s %s — %s", candidate.ID, candidate.Finder, allegation, rcOneLine(proposed, 100), last)
}

// rcPrintHistory prints one candidate's history, event by event.
func rcPrintHistory(w io.Writer, candidate rcCandidateTrace) {
	head := fmt.Sprintf("%s · %s", candidate.ID, candidate.Finder)
	if candidate.Allegation != 0 {
		head += fmt.Sprintf(" · allegation %d", candidate.Allegation)
	}
	fmt.Fprintf(w, "%s · ends: %s\n", head, candidate.End)
	for _, event := range candidate.Events {
		fmt.Fprintf(w, "  %-11s %s\n", event.Stage, event.Action)
		const indent = "              "
		switch {
		case event.Before != "" && event.After != "":
			fmt.Fprintf(w, "%sbefore: %s\n%safter:  %s\n", indent, event.Before, indent, event.After)
		case event.After != "":
			fmt.Fprintf(w, "%s%s\n", indent, event.After)
		}
		rcPrintDetails(w, indent, event.Details)
	}
}

// rcPrintDetails prints an event's details: the code line, the reason, the
// finding and the evidence on lines of their own, the rest on one line.
func rcPrintDetails(w io.Writer, indent string, details map[string]any) {
	own := []string{"code", "reason", "into", "finding", "plain", "held"}
	for _, key := range own {
		if value, ok := details[key]; ok && fmt.Sprint(value) != "" {
			fmt.Fprintf(w, "%s%s: %s\n", indent, key, rcDetailValue(value))
		}
	}
	var rest []string
	for key, value := range details {
		if key == "evidence" || key == "chunkFiles" || rcContains(own, key) {
			continue
		}
		rest = append(rest, fmt.Sprintf("%s %s", key, rcDetailValue(value)))
	}
	sort.Strings(rest)
	if len(rest) > 0 {
		fmt.Fprintf(w, "%s%s\n", indent, strings.Join(rest, " · "))
	}
	if files, ok := details["chunkFiles"].([]any); ok {
		for _, file := range files {
			fmt.Fprintf(w, "%schunk file: %s\n", indent, rcDetailValue(file))
		}
	}
	evidence, _ := details["evidence"].([]any)
	for _, entry := range evidence {
		ref, _ := entry.(map[string]any)
		where := fmt.Sprintf("source %v %s %v", ref["source"], ref["coord"], ref["lines"])
		if p, ok := ref["path"]; ok {
			where += fmt.Sprintf(" (%v)", p)
		}
		fmt.Fprintf(w, "%sevidence: %s\n", indent, where)
		if text, ok := ref["text"].(string); ok {
			for _, line := range strings.Split(text, "\n") {
				fmt.Fprintf(w, "%s  | %s\n", indent, line)
			}
		}
	}
}

// rcDetailValue prints a detail's value: text as it is, anything else as
// compact JSON.
func rcDetailValue(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}
