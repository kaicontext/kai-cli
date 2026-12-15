package main

// kai review-answer, given a review summary to show as the shape of the code.
//
// "@kaicontext summary" posts everything a review found, with a sample of
// the code under each point shown as its shape: names replaced, literal text
// hidden. The samples are cut from the code, and for an org whose code is
// kept out of the control plane's database the code is only here, in the
// job's clone. So the whole of that work happens here: the cited lines are
// read at the reviewed commit, the scanner (internal/codeshape) builds a
// placeholder version that cannot fail, a model rewrites it into something
// readable, and the model's text is scrubbed of every name and string the
// scanner found before it leaves the pod. What goes back is a finished
// summary with no code in it; the control plane only lays it out.
//
// The model is never trusted with the result. Its rewrite is taken point by
// point, a point it did not return whole keeps the scanner's version, and a
// call that fails changes nothing: the scanner's summary is the answer.
//
// kai-server does the same for orgs whose diff it stores
// (kailab-control/internal/api/review_summary_rewrite.go). The prompt format
// and the limits below are the same on both sides.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"kai/internal/codeshape"
)

const (
	// rcSummarySampleContext is how many lines are shown on each side of the
	// lines a point cites.
	rcSummarySampleContext = 3
	// rcSummarySampleMaxLines bounds one sample.
	rcSummarySampleMaxLines = 16
	// rcSummarySamplesPerPoint bounds the samples under one point.
	rcSummarySamplesPerPoint = 3
	// rcSummaryLineMax bounds one line of a sample: a minified file is one
	// line, and it is not a sample.
	rcSummaryLineMax = 400
	// rcSummarySampleMaxBytes bounds one rewritten sample.
	rcSummarySampleMaxBytes = 6000
	// rcSummaryBanListMax bounds the names and strings the model is told.
	rcSummaryBanListMax = 600

	rcSummaryTitleMax   = 140
	rcSummaryExplainMax = 1500
	rcSummaryWhenMax    = 600
	rcSummaryFixMax     = 1200
	rcSummaryNoteMax    = 800
	rcSummaryNitMax     = 600
)

// rcSummaryRange is a run of lines of the reviewed commit that a point
// rests on.
type rcSummaryRange struct {
	Path  string `json:"path"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// rcSummarySample is the shape of the code at one of a point's ranges. Range
// says which, by its index in the point's Ranges; From and To are the lines
// shown.
type rcSummarySample struct {
	Code  string `json:"code"`
	Range int    `json:"range"`
	From  int    `json:"from"`
	To    int    `json:"to"`
}

// rcSummaryPoint is one finding or decision of the review: its words, the
// lines it cites (given), and the shape of those lines (returned).
type rcSummaryPoint struct {
	ID      int               `json:"id"`
	Title   string            `json:"title,omitempty"`
	Explain string            `json:"explain"`
	When    string            `json:"when,omitempty"`
	Impact  string            `json:"impact,omitempty"`
	Fix     string            `json:"fix,omitempty"`
	Ranges  []rcSummaryRange  `json:"ranges,omitempty"`
	Samples []rcSummarySample `json:"samples,omitempty"`
}

// rcSummary is a review's summary. As input its text is the review's own
// and it has no samples. As output its text and samples are the shape of the
// code, and Rewritten says a model wrote any of it.
type rcSummary struct {
	Note      string           `json:"note,omitempty"`
	Points    []rcSummaryPoint `json:"points"`
	Nits      []string         `json:"nits,omitempty"`
	Rewritten bool             `json:"rewritten"`
}

// rcSummaryModelSample, rcSummaryModelPoint and rcSummaryModelText are the
// summary as the model sees and returns it: words and code, no line numbers.
type rcSummaryModelSample struct {
	Language string `json:"language,omitempty"`
	Code     string `json:"code"`
}

type rcSummaryModelPoint struct {
	ID      int                    `json:"id"`
	Title   string                 `json:"title,omitempty"`
	Explain string                 `json:"explain"`
	When    string                 `json:"when,omitempty"`
	Impact  string                 `json:"impact,omitempty"`
	Fix     string                 `json:"fix,omitempty"`
	Samples []rcSummaryModelSample `json:"samples,omitempty"`
}

type rcSummaryModelText struct {
	Note   string                `json:"note,omitempty"`
	Points []rcSummaryModelPoint `json:"points"`
	Nits   []string              `json:"nits,omitempty"`
}

// rcSummaryReadLines returns the lines of a file at the reviewed commit,
// false when the file is not there.
type rcSummaryReadLines func(file string) (lines []string, ok bool)

// rcSummaryAsk sends the rewrite's user turn to a model and returns its
// answer and the model that wrote it.
type rcSummaryAsk func(ctx context.Context, prompt string) (answer, model string, err error)

// rcSummaryCut is the lines of one sample, as they are in the file.
type rcSummaryCut struct {
	lines    []string
	from, to int
	more     bool
	ext      string
}

// rcSummarySampleCut reads the lines a range cites, with a little context.
// False for a file that is prose, is not at the commit, or is shorter than
// the range says.
func rcSummarySampleCut(readLines rcSummaryReadLines, cited rcSummaryRange) (rcSummaryCut, bool) {
	file, err := rcRepoPath(cited.Path)
	ext := strings.ToLower(path.Ext(cited.Path))
	if err != nil || codeshape.IsProse(ext) || cited.Start < 1 {
		return rcSummaryCut{}, false
	}
	lines, ok := readLines(file)
	if !ok || cited.Start > len(lines) {
		return rcSummaryCut{}, false
	}
	cut := rcSummaryCut{ext: ext}
	cut.from = max(1, cited.Start-rcSummarySampleContext)
	cut.to = min(len(lines), max(cited.Start, cited.End)+rcSummarySampleContext)
	if cut.to-cut.from+1 > rcSummarySampleMaxLines {
		cut.to, cut.more = cut.from+rcSummarySampleMaxLines-1, true
	}
	for number := cut.from; number <= cut.to; number++ {
		line := strings.TrimRight(lines[number-1], "\r")
		cut.lines = append(cut.lines, rcClip(line, rcSummaryLineMax))
	}
	return cut, true
}

// rcSummaryCuts reads every sample a summary's points call for, by point
// and by the range's index. At most rcSummarySamplesPerPoint per point.
func rcSummaryCuts(readLines rcSummaryReadLines, points []rcSummaryPoint) []map[int]rcSummaryCut {
	cuts := make([]map[int]rcSummaryCut, len(points))
	for i, point := range points {
		cuts[i] = map[int]rcSummaryCut{}
		for rangeIndex, cited := range point.Ranges {
			if len(cuts[i]) >= rcSummarySamplesPerPoint {
				break
			}
			if cut, ok := rcSummarySampleCut(readLines, cited); ok {
				cuts[i][rangeIndex] = cut
			}
		}
	}
	return cuts
}

func rcSummarySampleText(lines []string, more bool) string {
	if more {
		lines = append(append([]string(nil), lines...), "…")
	}
	return strings.Join(lines, "\n")
}

// rcSummaryClean is a text field on one line, bounded.
func rcSummaryClean(text string, limit int) string {
	oneLine := strings.Join(strings.Fields(text), " ")
	return rcClip(oneLine, limit)
}

// rcSummaryScan builds the two versions of a summary from the review's own
// text and the code: the scanner's shape of it, which is what is returned
// when no model improves on it, and the text and code as they are, which is
// what a model is given to rewrite. shape has read every sample when it
// returns, so its ban covers all of them.
func rcSummaryScan(given rcSummary, cuts []map[int]rcSummaryCut, shape *codeshape.Shape) (scanned rcSummary, original rcSummaryModelText) {
	// Every sample is read before any text, so a point's text uses the
	// placeholder a later point's sample gives a name.
	shaped := make([]map[int]string, len(cuts))
	for i, pointCuts := range cuts {
		shaped[i] = map[int]string{}
		for rangeIndex := range given.Points[i].Ranges {
			cut, ok := pointCuts[rangeIndex]
			if !ok {
				continue
			}
			lines := make([]string, len(cut.lines))
			for j, line := range cut.lines {
				lines[j] = shape.Line(line, cut.ext)
			}
			shaped[i][rangeIndex] = rcSummarySampleText(lines, cut.more)
		}
	}
	scanned.Note = shape.Prose(given.Note)
	original.Note = given.Note
	for i, point := range given.Points {
		scannedPoint := rcSummaryPoint{
			ID: point.ID, Title: shape.Prose(point.Title), Explain: shape.Prose(point.Explain),
			When: shape.Prose(point.When), Impact: shape.Prose(point.Impact), Fix: shape.Prose(point.Fix),
		}
		originalPoint := rcSummaryModelPoint{ID: point.ID, Title: point.Title, Explain: point.Explain, When: point.When, Impact: point.Impact, Fix: point.Fix}
		for rangeIndex, cited := range point.Ranges {
			cut, ok := cuts[i][rangeIndex]
			if !ok {
				continue
			}
			scannedPoint.Samples = append(scannedPoint.Samples, rcSummarySample{Code: shaped[i][rangeIndex], Range: rangeIndex, From: cut.from, To: cut.to})
			language := strings.TrimPrefix(strings.ToLower(path.Ext(cited.Path)), ".")
			originalPoint.Samples = append(originalPoint.Samples, rcSummaryModelSample{Language: language, Code: rcSummarySampleText(cut.lines, cut.more)})
		}
		scanned.Points = append(scanned.Points, scannedPoint)
		original.Points = append(original.Points, originalPoint)
	}
	for _, nit := range given.Nits {
		scanned.Nits = append(scanned.Nits, shape.Prose(nit))
		original.Nits = append(original.Nits, nit)
	}
	return scanned, original
}

// rcSummaryBanList is the ban as the model is told it, bounded.
func rcSummaryBanList(ban *codeshape.Ban) []string {
	list := ban.List()
	for i, banned := range list {
		list[i] = rcSummaryClean(banned, 120)
	}
	if len(list) > rcSummaryBanListMax {
		list = list[:rcSummaryBanListMax]
	}
	return list
}

// rcSummaryPrompt is the rewrite's user turn: what must not be used, then
// the summary.
func rcSummaryPrompt(original rcSummaryModelText, doNotUse []string) (string, error) {
	summary, err := json.MarshalIndent(original, "", " ")
	if err != nil {
		return "", err
	}
	banned, err := json.Marshal(doNotUse)
	if err != nil {
		return "", err
	}
	return "DO_NOT_USE:\n" + string(banned) + "\n\nSUMMARY:\n" + string(summary) + "\n", nil
}

// rcParseSummaryRewrite reads the model's JSON, with or without a code fence
// or a sentence around it.
func rcParseSummaryRewrite(answer string) (rcSummaryModelText, error) {
	var rewrite rcSummaryModelText
	from, to := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	if from < 0 || to <= from {
		return rewrite, errors.New("the model returned no JSON")
	}
	if err := json.Unmarshal([]byte(answer[from:to+1]), &rewrite); err != nil {
		return rewrite, fmt.Errorf("the model's JSON: %w", err)
	}
	return rewrite, nil
}

// rcSummaryUnfenced is a sample without the code fence a model may have put
// round it, and without blank lines at either end. Indentation is kept.
func rcSummaryUnfenced(code string) string {
	code = strings.Trim(strings.ReplaceAll(code, "\r\n", "\n"), "\n")
	if strings.HasPrefix(strings.TrimSpace(code), "```") {
		lines := strings.Split(code, "\n")[1:]
		if count := len(lines); count > 0 && strings.HasPrefix(strings.TrimSpace(lines[count-1]), "```") {
			lines = lines[:count-1]
		}
		code = strings.Trim(strings.Join(lines, "\n"), "\n")
	}
	return strings.TrimRight(code, " \t\n")
}

// rcMergeSummaryRewrite takes the model's rewrite over the scanner's
// summary, point by point, scrubbing what it takes. A point the model did
// not return whole keeps the scanner's text and samples.
func rcMergeSummaryRewrite(scanned rcSummary, rewrite rcSummaryModelText, ban *codeshape.Ban) rcSummary {
	merged := scanned
	merged.Points = append([]rcSummaryPoint(nil), scanned.Points...)
	merged.Nits = append([]string(nil), scanned.Nits...)
	rewritten := map[int]rcSummaryModelPoint{}
	for _, point := range rewrite.Points {
		rewritten[point.ID] = point
	}
	// A field the review left empty stays empty; one the model left empty
	// keeps the scanner's. Any field taken from the model makes the summary
	// a rewritten one.
	text := func(scannerText, modelText string, limit int) string {
		if modelText = rcSummaryClean(modelText, limit); scannerText == "" || modelText == "" {
			return scannerText
		}
		merged.Rewritten = true
		return ban.Prose(modelText)
	}
	for i, scannedPoint := range scanned.Points {
		modelPoint, ok := rewritten[scannedPoint.ID]
		if !ok || strings.TrimSpace(modelPoint.Explain) == "" || len(modelPoint.Samples) != len(scannedPoint.Samples) {
			continue
		}
		mergedPoint := scannedPoint
		mergedPoint.Samples = append([]rcSummarySample(nil), scannedPoint.Samples...)
		whole := true
		for j := range mergedPoint.Samples {
			code := rcSummaryUnfenced(modelPoint.Samples[j].Code)
			if code == "" || len(code) > rcSummarySampleMaxBytes {
				whole = false
				break
			}
			mergedPoint.Samples[j].Code = ban.Code(code)
		}
		if !whole {
			continue
		}
		mergedPoint.Title = text(scannedPoint.Title, modelPoint.Title, rcSummaryTitleMax)
		mergedPoint.Explain = text(scannedPoint.Explain, modelPoint.Explain, rcSummaryExplainMax)
		mergedPoint.When = text(scannedPoint.When, modelPoint.When, rcSummaryWhenMax)
		mergedPoint.Impact = text(scannedPoint.Impact, modelPoint.Impact, rcSummaryWhenMax)
		mergedPoint.Fix = text(scannedPoint.Fix, modelPoint.Fix, rcSummaryFixMax)
		merged.Points[i] = mergedPoint
		merged.Rewritten = true
	}
	if len(rewrite.Nits) == len(scanned.Nits) {
		for i := range merged.Nits {
			merged.Nits[i] = text(scanned.Nits[i], rewrite.Nits[i], rcSummaryNitMax)
		}
	}
	merged.Note = text(scanned.Note, rewrite.Note, rcSummaryNoteMax)
	return merged
}

// rcShapeSummary turns a review's summary into the shape of its code. It
// always returns a summary: the model's rewrite where it came back whole,
// the scanner's everywhere else. rewriteErr says why the model's was not
// used at all; model is "" then.
func rcShapeSummary(ctx context.Context, ask rcSummaryAsk, readLines rcSummaryReadLines, given rcSummary) (shaped rcSummary, model string, rewriteErr error) {
	cuts := rcSummaryCuts(readLines, given.Points)
	shape := codeshape.New()
	scanned, original := rcSummaryScan(given, cuts, shape)
	ban := shape.Ban()
	prompt, err := rcSummaryPrompt(original, rcSummaryBanList(ban))
	if err != nil {
		return scanned, "", err
	}
	answer, model, err := ask(ctx, prompt)
	if err != nil {
		return scanned, "", err
	}
	rewrite, err := rcParseSummaryRewrite(answer)
	if err != nil {
		return scanned, "", err
	}
	return rcMergeSummaryRewrite(scanned, rewrite, ban), model, nil
}

// rcSummaryCommit is the commit the review read, which is where its line
// numbers point. named is the one the task gives; head is the pull request's
// head the job checked out. False when a named commit is not in this clone:
// lines of some other commit would be the wrong code.
func rcSummaryCommit(named, head string, resolve func(revision string) (string, error)) (string, bool) {
	named = strings.TrimSpace(named)
	if named == "" {
		return head, true
	}
	if strings.HasPrefix(named, "-") {
		return "", false
	}
	hash, err := resolve(named)
	if err != nil {
		return "", false
	}
	return hash, true
}

// rcAnswerSummary runs a summary task: the shape of input.Summary, as the
// JSON answer of the task.
func rcAnswerSummary(ctx context.Context, ask rcSummaryAsk, readLines rcSummaryReadLines, input rcAnswerInput) (*rcAnswerOutput, error) {
	shaped, model, rewriteErr := rcShapeSummary(ctx, ask, readLines, *input.Summary)
	if rewriteErr != nil {
		fmt.Fprintf(os.Stderr, "  summary: the model's rewrite was not used, returning the scanner's: %v\n", rewriteErr)
	}
	answer, err := json.Marshal(shaped)
	if err != nil {
		return nil, err
	}
	return &rcAnswerOutput{Answer: string(answer), Stance: rcAnswerTaskStance(input.Task), Model: model}, nil
}
