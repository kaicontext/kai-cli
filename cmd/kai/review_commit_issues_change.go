package main

// review_commit_issues_change.go — the change the issue judge is shown, and the
// record of how much of it that was.
//
// The review's own diff is cut at a byte limit and drops files before that, so
// "the diff does not show it" and "the judge was not given it" look the same
// from the judge's side. A criterion must not be reported met by a judge that
// missed the code, so the judge gets a diff built here:
//   - every file git says changed between the exact base and head is listed,
//     before anything is dropped, with what happened to it;
//   - whole files are fitted into the budget, and one that does not fit is left
//     out rather than cut. Only a file larger than the whole budget is cut, at
//     a line;
//   - each file's entry says whether the judge got all of it, part or none, and
//     why, and the judge is told the names of the ones it did not get in full.

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

// How much of a changed file the judge was shown. kai-server also knows
// "opened", for a judge that reads files itself; this one has no tools.
const (
	rcShownFull    = "full"
	rcShownPartial = "partial"
	rcShownOmitted = "omitted"
)

// Why a changed file was not shown in full.
const (
	rcUnshownSize      = "size"
	rcUnshownGenerated = "generated"
	rcUnshownBinary    = "binary"
	rcUnshownLockfile  = "lockfile"
	rcUnshownSubmodule = "submodule"
)

// What happened to a changed file.
const (
	rcChangeAdded       = "added"
	rcChangeModified    = "modified"
	rcChangeDeleted     = "deleted"
	rcChangeRenamed     = "renamed"
	rcChangeTypeChanged = "type_changed"
)

const (
	// rcJudgeMaxFiles is the longest file list kai-server takes, which is the
	// most files GitHub lists for a pull request.
	rcJudgeMaxFiles = 3000
	// rcJudgeCutMinBytes is the least room worth filling with the start of a
	// file that is larger than the whole budget.
	rcJudgeCutMinBytes = 4 << 10
	// rcJudgeNamedFiles is how many files not shown in full are named to the
	// judge, and rcJudgeReportedFiles how many in the result people read.
	rcJudgeNamedFiles    = 200
	rcJudgeReportedFiles = 20
	rcSubmoduleMode      = "160000"
)

// rcJudgeFile is one changed file and how much of it the judge was shown.
type rcJudgeFile struct {
	Path    string `json:"path"`
	OldPath string `json:"old_path,omitempty"`
	Change  string `json:"change"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
}

// rcJudgeManifest is every file changed between one base and one head.
type rcJudgeManifest struct {
	BaseSHA string        `json:"base_sha"`
	HeadSHA string        `json:"head_sha"`
	Files   []rcJudgeFile `json:"files"`
}

// rcJudgeChange is what the judge is given.
type rcJudgeChange struct {
	Diff string
	// Manifest is nil when the changed files could not be listed. Nothing
	// judged from such a change is reported met.
	Manifest *rcJudgeManifest
	// Problem says why Manifest is nil.
	Problem string
}

// unseen is the changed files the judge was not shown in full.
func (change rcJudgeChange) unseen() []rcJudgeFile {
	if change.Manifest == nil {
		return nil
	}
	var files []rcJudgeFile
	for _, file := range change.Manifest.Files {
		if file.Status != rcShownFull {
			files = append(files, file)
		}
	}
	return files
}

// gap says what kept the judge from seeing the whole change, "" when nothing
// did.
func (change rcJudgeChange) gap() string {
	if change.Manifest == nil {
		return "it is not known which changed files the reviewer was shown (" + change.Problem + ")."
	}
	files := change.unseen()
	if len(files) == 0 {
		return ""
	}
	return fmt.Sprintf("%d changed file(s) were not shown to the reviewer in full: %s.", len(files), rcNameJudgeFiles(files, rcJudgeReportedFiles))
}

// rcNameJudgeFiles names up to limit files with the reason each was not shown.
func rcNameJudgeFiles(files []rcJudgeFile, limit int) string {
	var names []string
	for i, file := range files {
		if i == limit {
			names = append(names, fmt.Sprintf("and %d more", len(files)-limit))
			break
		}
		names = append(names, fmt.Sprintf("`%s` (%s, %s)", strings.ReplaceAll(file.Path, "`", "'"), file.Status, file.Reason))
	}
	return strings.Join(names, ", ")
}

// rcIssueJudgeBase is what the judged change is measured from: the exact base
// the review job names, else the ref the review was given, else the commit's
// parent.
func rcIssueJudgeBase(jobBase, reviewBase, head string) string {
	for _, base := range []string{jobBase, reviewBase} {
		if base = strings.TrimSpace(base); base != "" {
			return base
		}
	}
	return head + "^"
}

// rcBuildJudgeChange is the change between base and head for the judge, within
// maxBytes. base and head are commits, or names of commits. When the changed
// files cannot be listed the judge still gets fallbackDiff, and Problem is set.
func rcBuildJudgeChange(ctx context.Context, base, head, fallbackDiff string, maxBytes int) rcJudgeChange {
	change, err := rcReadJudgeChange(ctx, base, head, maxBytes)
	if err != nil {
		return rcJudgeChange{Diff: fallbackDiff, Problem: err.Error()}
	}
	return change
}

func rcReadJudgeChange(ctx context.Context, base, head string, maxBytes int) (rcJudgeChange, error) {
	baseSHA, err := rcJudgeCommit(ctx, base)
	if err != nil {
		return rcJudgeChange{}, errors.New("the base commit is not in this checkout")
	}
	headSHA, err := rcJudgeCommit(ctx, head)
	if err != nil {
		return rcJudgeChange{}, errors.New("the reviewed commit is not in this checkout")
	}
	listing, err := rcJudgeGitDiff(ctx, baseSHA, headSHA, "--raw", "-z", "--no-abbrev")
	if err != nil {
		return rcJudgeChange{}, errors.New("git could not list the changed files")
	}
	entries, err := rcParseRawDiff(listing)
	if err != nil {
		return rcJudgeChange{}, err
	}
	if len(entries) == 0 {
		return rcJudgeChange{}, errors.New("git lists no changed file")
	}
	if len(entries) > rcJudgeMaxFiles {
		return rcJudgeChange{}, fmt.Errorf("the change has more than %d files", rcJudgeMaxFiles)
	}
	patch, err := rcJudgeGitDiff(ctx, baseSHA, headSHA, "--patch")
	if err != nil {
		return rcJudgeChange{}, errors.New("git could not read the change")
	}
	sections, err := rcMatchSections(entries, patch)
	if err != nil {
		return rcJudgeChange{}, err
	}
	diff, files := rcPackJudgeDiff(entries, sections, maxBytes)
	return rcJudgeChange{Diff: diff, Manifest: &rcJudgeManifest{BaseSHA: baseSHA, HeadSHA: headSHA, Files: files}}, nil
}

func rcJudgeCommit(ctx context.Context, name string) (string, error) {
	resolved, err := rcJudgeGit(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", name+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resolved), nil
}

// rcJudgeGit runs git and returns what it printed. WaitDelay bounds the wait
// for a cancelled git whose own children still hold its output open.
func rcJudgeGit(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	return string(out), err
}

// rcJudgeGitDiff is the change from where head left base, as GitHub shows a
// pull request. The options keep a user's or repository's git settings from
// changing which files are listed or in what order.
func rcJudgeGitDiff(ctx context.Context, baseSHA, headSHA string, format ...string) (string, error) {
	args := []string{"--no-pager", "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-relative",
		"--find-renames", "--ignore-submodules=none", "--submodule=short", "--src-prefix=a/", "--dst-prefix=b/"}
	args = append(args, format...)
	args = append(args, baseSHA+"..."+headSHA, "--")
	return rcJudgeGit(ctx, args...)
}

// rcRawEntry is one changed file as `git diff --raw -z` lists it.
type rcRawEntry struct {
	Path, OldPath, Change string
	Submodule             bool
}

// rcParseRawDiff reads `git diff --raw -z`: for each file
// ":<old mode> <new mode> <old id> <new id> <letter>" NUL path NUL, with a
// second path after a rename's.
func rcParseRawDiff(listing string) ([]rcRawEntry, error) {
	unreadable := errors.New("git's list of changed files could not be read")
	fields := strings.Split(strings.TrimSuffix(listing, "\x00"), "\x00")
	if listing == "" {
		return nil, nil
	}
	var entries []rcRawEntry
	for i := 0; i < len(fields); {
		header := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if !strings.HasPrefix(fields[i], ":") || len(header) != 5 || i+1 >= len(fields) {
			return nil, unreadable
		}
		entry := rcRawEntry{Path: fields[i+1], Submodule: header[0] == rcSubmoduleMode || header[1] == rcSubmoduleMode}
		i += 2
		switch header[4][0] {
		case 'A':
			entry.Change = rcChangeAdded
		case 'M':
			entry.Change = rcChangeModified
		case 'D':
			entry.Change = rcChangeDeleted
		case 'T':
			entry.Change = rcChangeTypeChanged
		case 'R':
			if i >= len(fields) {
				return nil, unreadable
			}
			entry.Change, entry.OldPath, entry.Path = rcChangeRenamed, entry.Path, fields[i]
			i++
		default:
			return nil, unreadable
		}
		if entry.Path == "" || !utf8.ValidString(entry.Path) || !utf8.ValidString(entry.OldPath) {
			return nil, errors.New("a changed file's name is not text")
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// rcMatchSections gives each listed file its part of the patch. Git writes both
// in one order, and a file that changed type as two parts, a removal and an
// addition. Matching by order needs no path read back out of the patch, where
// git quotes unusual names.
func rcMatchSections(entries []rcRawEntry, patch string) ([][]string, error) {
	var parts [][]string
	for _, line := range strings.SplitAfter(patch, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			parts = append(parts, nil)
		}
		if len(parts) == 0 {
			if line == "" {
				continue
			}
			return nil, errors.New("the change does not start with a file")
		}
		if line != "" {
			parts[len(parts)-1] = append(parts[len(parts)-1], line)
		}
	}
	sections := make([][]string, len(entries))
	next := 0
	for i, entry := range entries {
		count := 1
		if entry.Change == rcChangeTypeChanged {
			count = 2
		}
		if next+count > len(parts) {
			return nil, errors.New("git's patch does not cover every changed file")
		}
		for _, part := range parts[next : next+count] {
			sections[i] = append(sections[i], part...)
		}
		next += count
	}
	if next != len(parts) {
		return nil, errors.New("git's patch has more files than its list")
	}
	return sections, nil
}

// rcPackJudgeDiff fits the change into maxBytes, whole files first, in git's
// order, and says how much of each file went in.
func rcPackJudgeDiff(entries []rcRawEntry, sections [][]string, maxBytes int) (string, []rcJudgeFile) {
	paths := make([]string, len(entries))
	for i, entry := range entries {
		paths[i] = entry.Path
	}
	bump := rcVendorBump(paths)
	files := make([]rcJudgeFile, len(entries))
	texts := make([]string, len(entries))
	room := maxBytes
	var oversized []int
	for i, entry := range entries {
		text, status, reason := rcJudgeFileText(entry, sections[i], bump)
		if len(text) > room {
			if status == rcShownFull {
				reason = rcUnshownSize
				if len(text) > maxBytes {
					oversized = append(oversized, i)
					texts[i] = text
				}
			}
			status = rcShownOmitted
		} else {
			texts[i] = text
			room -= len(text)
		}
		files[i] = rcJudgeFile{Path: entry.Path, OldPath: entry.OldPath, Change: entry.Change, Status: status, Reason: reason}
	}
	const cutNote = "... (the rest of this file's change is not shown)\n"
	for _, i := range oversized {
		text := texts[i]
		texts[i] = ""
		if room < rcJudgeCutMinBytes {
			continue
		}
		cut := strings.LastIndexByte(text[:room-len(cutNote)], '\n') + 1
		if cut == 0 {
			continue // one line longer than the room: none of it is shown
		}
		texts[i] = text[:cut] + cutNote
		files[i].Status = rcShownPartial
		room -= len(texts[i])
	}
	return strings.Join(texts, ""), files
}

// rcJudgeFileText is what the judge would be shown of one file, and how much of
// the file's change that is.
func rcJudgeFileText(entry rcRawEntry, section []string, vendorBump bool) (text, status, reason string) {
	var shown strings.Builder
	kind := rcFileKindOf(entry.Path, vendorBump)
	switch {
	case entry.Submodule:
		// The two commit ids say nothing about the code between them.
		rcWriteLines(&shown, section)
		return shown.String(), rcShownPartial, rcUnshownSubmodule
	case rcHasBinaryLine(section):
		return "", rcShownOmitted, rcUnshownBinary
	case kind == rcFileOmit:
		return "", rcShownOmitted, rcUnshownGenerated
	case kind == rcFileLockSummary:
		rcWriteLockSummary(&shown, section)
		return shown.String(), rcShownPartial, rcUnshownLockfile
	}
	rcWriteLines(&shown, section)
	return shown.String(), rcShownFull, ""
}
