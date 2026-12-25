package main

// review_commit_finder_files.go — which changed files' diffs the main finder
// was given whole.
//
// The finder's diff is cut at a byte limit, and lockfiles, generated and binary
// files are shortened in it whatever its size. rcRunDiff's sizes can say that
// something was lost but not what. This lists every changed file with how much
// of its own diff was in the prompt. It comes from the sections the prompt was
// built from, so a file is "full" only when its last byte was really there.
//
// "full" is the only proof that a file was covered. Opened is not: it says the
// reviewer saw some of the file. Even a view of the whole file would not show
// the lines the change removes, so no amount of opening makes a file covered.

import (
	"slices"
	"strconv"
	"strings"
)

// How much of a changed file's diff the main finder was given.
const (
	rcFinderFull    = "full"
	rcFinderPartial = "partial"
	rcFinderOmitted = "omitted"
)

// Why a file's diff was not given whole.
const (
	rcFinderCutSize      = "size"
	rcFinderCutGenerated = "generated" // vendored, generated or minified
	rcFinderCutBinary    = "binary"
	rcFinderCutLockfile  = "lockfile"
)

// rcFinderFile is one changed file and how much of its diff the main finder
// was given.
type rcFinderFile struct {
	// Path is the file's exact path in the repository, after a rename.
	Path string `json:"path"`
	// From is the path a rename or copy came from.
	From string `json:"from,omitempty"`
	// Listed is the bundle's diff.files name for this file when it is not
	// Path: --numstat's spelling of a rename or an unusual name, up to its
	// first space.
	Listed string `json:"listed,omitempty"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	// Deleted is set for a file the change removes: there is nothing left to
	// open in the checkout, so a tool call naming it read nothing.
	Deleted bool `json:"deleted,omitempty"`
	// Opened is set when a view of this exact file showed the reviewer some of
	// its lines (review_commit_views.go). It may have been one line, and never
	// a removed one: it says what the reviewer looked at, and is no proof that
	// the change to the file was covered.
	Opened bool `json:"opened,omitempty"`
	// Asset is image, font or media for a file whose whole content was found to
	// be one (review_commit_assets.go), so it has no code to review.
	Asset string `json:"asset,omitempty"`
}

// rcDiffSection is one file's part of the diff rcRenderReviewDiff wrote.
type rcDiffSection struct {
	Path    string
	Deleted bool
	// Reduced is why the reviewer's text is not the file's own diff, "" when
	// it is.
	Reduced string
	// Start and End are its byte offsets in the rendered diff.
	Start, End int
}

// rcAnyReduced reports whether any file is not in the rendered diff as its own
// whole diff.
func rcAnyReduced(sections []rcDiffSection) bool {
	return slices.ContainsFunc(sections, func(section rcDiffSection) bool { return section.Reduced != "" })
}

// rcFinderFiles says how much of each section is in the first sentBytes of the
// rendered diff, one entry per path in the diff's order. git writes a file
// that changed type (a file replaced by a symlink) as a removal and an
// addition of one path: it is full only when both parts are, and not deleted.
func rcFinderFiles(sections []rcDiffSection, sentBytes int) []rcFinderFile {
	files := make([]rcFinderFile, 0, len(sections))
	index := make(map[string]int, len(sections))
	for _, section := range sections {
		file := rcFinderFileOf(section, sentBytes)
		earlier, repeated := index[section.Path]
		if !repeated {
			index[section.Path] = len(files)
			files = append(files, file)
			continue
		}
		merged := &files[earlier]
		merged.Deleted = merged.Deleted && file.Deleted
		if merged.Status != file.Status {
			merged.Status = rcFinderPartial
		}
		if merged.Reason == "" {
			merged.Reason = file.Reason
		}
	}
	return files
}

func rcFinderFileOf(section rcDiffSection, sentBytes int) rcFinderFile {
	file := rcFinderFile{Path: section.Path, Reason: section.Reduced, Deleted: section.Deleted}
	switch {
	case section.Reduced == rcFinderCutGenerated, section.Reduced == rcFinderCutBinary:
		// Only its name was ever going to be there.
		file.Status = rcFinderOmitted
	case section.Start >= sentBytes:
		file.Status, file.Reason = rcFinderOmitted, rcFinderCutSize
	case section.End > sentBytes:
		file.Status, file.Reason = rcFinderPartial, rcFinderCutSize
	case section.Reduced != "":
		file.Status = rcFinderPartial
	default:
		file.Status = rcFinderFull
	}
	return file
}

// rcSectionFile is the path a section changes, as it is in the repository, and
// whether the section removes it. rcSectionPath gives the path as the diff
// spells it, and git quotes and escapes a name with non-ASCII or control
// characters in it.
func rcSectionFile(section []string) (path string, deleted bool) {
	if len(section) == 0 {
		return "", false
	}
	for _, line := range section[1:] {
		if strings.HasPrefix(line, "@@") {
			break
		}
		if strings.HasPrefix(line, "deleted file mode ") {
			deleted = true
		}
	}
	header := strings.TrimRight(section[0], "\r\n")
	if start := strings.LastIndex(header, ` "b/`); start >= 0 && strings.HasSuffix(header, `"`) {
		// git's escapes (\t, \", \\ and octal bytes) are all Go's too.
		if name, err := strconv.Unquote(header[start+1:]); err == nil {
			return strings.TrimPrefix(name, "b/"), deleted
		}
	}
	return rcSectionPath(section), deleted
}
