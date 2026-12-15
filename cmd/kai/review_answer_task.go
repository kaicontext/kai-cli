package main

// kai review-answer, given a task.
//
// The reply job exists so that an org whose code may only reach a model from
// its own job pods can still have a reply to a finding answered. Two other
// things a person can ask Kai for on a pull request need a model and the
// org's code as well: the summary of a review rewritten as the shape of the
// code, and working out what a review did with a defect it did not report.
// For those orgs the control plane cannot make that call either, so it sends
// the job a task instead of a reply.
//
// A task carries its own system prompt and its whole user turn (Question).
// The command runs the same loop over the same commit with the same two
// read-only tools, and returns the model's answer as it was written: the
// control plane parses it, checks it, and decides what is posted. Nothing
// here knows what a miss is. The one task this command does more for is the
// summary, whose code samples can only be cut here (review_answer_summary.go).
//
// The stance of a task's answer is "task:" and the task's name. The reply
// workflow forwards the stance, so the control plane can tell an answer
// written for its task from the reply an older kai, which ignores these
// fields, would write to the same input.

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	// rcAnswerTaskInputLimit bounds a task's user turn. The job hands the
	// input over in one environment variable, which Linux caps at 128 KB.
	rcAnswerTaskInputLimit = 110 << 10
	// rcAnswerTaskMaxTokens is the most output a task may ask for per turn.
	rcAnswerTaskMaxTokens = 16000
	// rcAnswerTaskStancePrefix starts the stance of a task's answer.
	rcAnswerTaskStancePrefix = "task:"
)

// rcAnswerTaskTimeout bounds one task (a var so tests can shorten it). A
// rewritten summary is long output, so it gets longer than a reply.
var rcAnswerTaskTimeout = 9 * time.Minute

var rcAnswerTaskNameRe = regexp.MustCompile(`^[a-z][a-z_]{0,23}$`)

// isTask reports whether the input is a task, not a reply to a finding.
func (input rcAnswerInput) isTask() bool {
	return strings.TrimSpace(input.Task) != ""
}

// rcAnswerTaskStance is the stance a task's answer is returned with.
func rcAnswerTaskStance(task string) string {
	return rcAnswerTaskStancePrefix + strings.TrimSpace(task)
}

// rcValidateAnswerInput checks an input has what its kind needs: a task its
// name, system prompt and question; a reply its question and finding.
func rcValidateAnswerInput(input rcAnswerInput) error {
	if input.isTask() {
		return rcValidateAnswerTask(input)
	}
	if strings.TrimSpace(input.Question) == "" || strings.TrimSpace(input.Finding) == "" {
		return errors.New("needs a question and a finding")
	}
	return nil
}

// rcValidateAnswerTask checks a task has what it needs to run.
func rcValidateAnswerTask(input rcAnswerInput) error {
	if !rcAnswerTaskNameRe.MatchString(strings.TrimSpace(input.Task)) {
		return fmt.Errorf("task %q is not a task name", input.Task)
	}
	if strings.TrimSpace(input.System) == "" {
		return errors.New("a task needs a system prompt")
	}
	// A summary task's user turn is built here, from the summary and the
	// code; any other task brings its own.
	if input.Summary == nil && strings.TrimSpace(input.Question) == "" {
		return errors.New("a task needs a question")
	}
	if input.Summary != nil && len(input.Summary.Points)+len(input.Summary.Nits) == 0 {
		return errors.New("a summary task needs a point or a nit")
	}
	return nil
}

// rcAnswerTaskPrompt is a task's user turn: its question, whole.
func rcAnswerTaskPrompt(input rcAnswerInput) (string, error) {
	prompt := strings.TrimSpace(input.Question)
	if len(prompt) > rcAnswerTaskInputLimit {
		return "", fmt.Errorf("the task's input is %d bytes, over the %d limit", len(prompt), rcAnswerTaskInputLimit)
	}
	return prompt, nil
}

// rcAnswerSettings is how one answer is asked for.
type rcAnswerSettings struct {
	system    string
	maxTokens int
	lookups   bool
	timeout   time.Duration
}

// rcAnswerSettingsFor is a reply's settings, or the ones a task names. A
// task's output limit is its own, bounded by rcAnswerTaskMaxTokens and never
// under a reply's.
func rcAnswerSettingsFor(input rcAnswerInput) rcAnswerSettings {
	if !input.isTask() {
		return rcAnswerSettings{system: rcAnswerSystem, maxTokens: rcAnswerMaxTokens, lookups: true, timeout: rcAnswerTimeout}
	}
	maxTokens := min(max(input.MaxTokens, rcAnswerMaxTokens), rcAnswerTaskMaxTokens)
	return rcAnswerSettings{system: input.System, maxTokens: maxTokens, lookups: !input.NoLookups, timeout: rcAnswerTaskTimeout}
}
