package main

// kai review-trace: read what each stage did to each finding of a saved
// review.
//
// A review run with KAI_REVIEW_TRACE=1 keeps in its bundle every finder
// bullet's history (challenge.trace, review_commit_history.go) and each
// allegation's stage record (review_commit_trace.go). This prints them as
// text: the code a bullet cites, the finder's words, and each stage's
// decision and reason. It reads only the local bundle, such as one downloaded
// from the benchmark's bucket: no server, no model. Hidden: it is a
// measurement tool, not a product feature.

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
)

var reviewTraceCmd = &cobra.Command{
	Use:    "review-trace",
	Short:  "Show what each stage did to each finding of a saved review (benchmark tool)",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE:   runReviewTrace,
}

func init() {
	reviewTraceCmd.Flags().StringVar(&traceRecord, "record", "", "a saved review JSON written with KAI_REVIEW_TRACE=1")
	reviewTraceCmd.Flags().IntVar(&traceID, "id", 0, "show one allegation's history, with the candidates merged into it")
	reviewTraceCmd.Flags().StringVar(&traceCandidate, "candidate", "", "show one candidate's history, such as main-3 or sweep-c4-2")
	reviewTraceCmd.Flags().StringVar(&traceStage, "stage", "", "list the candidates whose history ends at this stage, one line each (published, parser, merged, no_draft, speculative, fact_check, withheld, rank, gate, grouped)")
	rootCmd.AddCommand(reviewTraceCmd)
}

// rcTraceQuery is what to show: one allegation, one candidate, the
// candidates that end at one stage, or (all empty) a summary.
type rcTraceQuery struct {
	ID        int
	Candidate string
	Stage     string
}

func runReviewTrace(cmd *cobra.Command, _ []string) error {
	query := rcTraceQuery{ID: traceID, Candidate: traceCandidate, Stage: traceStage}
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
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if rec.Challenge == nil || len(rec.Challenge.Trace) == 0 {
		return fmt.Errorf("%s has no challenge.trace: review it with KAI_REVIEW_TRACE=1", path)
	}
	return rcPrintTrace(w, rec.Challenge, query)
}

// rcPrintTrace prints what query asks for from a traced challenge record.
func rcPrintTrace(w io.Writer, res *rcChallengeResult, query rcTraceQuery) error {
	asked := 0
	for _, set := range []bool{query.ID != 0, query.Candidate != "", query.Stage != ""} {
		if set {
			asked++
		}
	}
	if asked > 1 {
		return fmt.Errorf("give one of --id, --candidate and --stage")
	}
	byID := map[string]rcCandidateTrace{}
	for _, candidate := range res.Trace {
		byID[candidate.ID] = candidate
	}
	switch {
	case query.ID != 0:
		for _, allegation := range res.Allegations {
			if allegation.ID == query.ID {
				rcPrintAllegation(w, allegation, byID)
				return nil
			}
		}
		return fmt.Errorf("no allegation %d", query.ID)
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
	rcPrintTraceSummary(w, res)
	return nil
}

// rcPrintTraceSummary prints the accounting, where the candidates end, and
// each allegation with its candidates.
func rcPrintTraceSummary(w io.Writer, res *rcChallengeResult) {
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
	fmt.Fprintln(w, "\nallegations:")
	for _, allegation := range res.Allegations {
		fmt.Fprintf(w, "  %3d  %-10s %s\n       candidates: %s\n", allegation.ID, allegation.Status, rcOneLine(allegation.Issue, 110), strings.Join(allegation.Candidates, ", "))
	}
}

// rcPrintAllegation prints an allegation, then the history of each of its
// candidates, the one it was checked as first.
func rcPrintAllegation(w io.Writer, allegation rcAllegationResult, candidates map[string]rcCandidateTrace) {
	fmt.Fprintf(w, "allegation %d · %s\n", allegation.ID, allegation.Status)
	fmt.Fprintf(w, "  issue:  %s\n", allegation.Issue)
	if allegation.Reason != "" {
		fmt.Fprintf(w, "  reason: %s\n", allegation.Reason)
	}
	if allegation.CheckVerdict != "" {
		fmt.Fprintf(w, "  check:  %s — %s\n", allegation.CheckVerdict, allegation.CheckReason)
	}
	fmt.Fprintf(w, "  candidates: %s\n", strings.Join(allegation.Candidates, ", "))
	for _, id := range allegation.Candidates {
		if candidate, ok := candidates[id]; ok {
			fmt.Fprintln(w)
			rcPrintHistory(w, candidate)
		}
	}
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
