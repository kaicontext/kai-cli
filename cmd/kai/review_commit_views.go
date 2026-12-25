package main

// review_commit_views.go — which changed files the reviewer really read.
//
// A tool call is not a read. kai_view answers without the file for one that is
// binary, too large, missing or past its end, and a search can name a file and
// show none of it. A file counts as opened only when a view printed lines of
// it and those lines are the reviewed commit's.
//
// It does not say how much was read: one real line is enough. So this is a
// record of what the reviewer looked at, and never of what it covered
// (review_commit_finder_files.go).

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/tools"
)

// rcView is one kai_view call that did not report an error, and its answer.
type rcView struct {
	// Path is as the reviewer wrote it.
	Path    string
	Content string
}

// rcViews pairs each kai_view call of a run with its answer. Some providers
// use an id again on a later turn, so an answer belongs to the last call with
// its id, and to none when two calls are waiting on the same one.
func rcViews(transcript []message.Message) []rcView {
	var views []rcView
	waiting := map[string]string{}
	for _, msg := range transcript {
		for _, part := range msg.Parts {
			switch entry := part.(type) {
			case message.ToolCall:
				var args struct {
					FilePath string `json:"file_path"`
				}
				isView := tools.Canonical(entry.Name) == tools.NameView && json.Unmarshal([]byte(entry.Input), &args) == nil
				if _, repeated := waiting[entry.ID]; repeated || !isView {
					args.FilePath = ""
				}
				waiting[entry.ID] = args.FilePath
			case message.ToolResult:
				path := waiting[entry.ToolCallID]
				delete(waiting, entry.ToolCallID)
				if path != "" && !entry.IsError && tools.Canonical(entry.Name) == tools.NameView {
					views = append(views, rcView{Path: path, Content: entry.Content})
				}
			}
		}
	}
	return views
}

// rcViewedLine is how kai_view prints a line: its number from 1, then the text.
var rcViewedLine = regexp.MustCompile(`^(\d+): (.*)$`)

// rcViewShows reports whether a view's answer is lines of the file: numbered
// one after another, each the text the file has there, at least one of them
// not blank. The only lines allowed before them are the tool's own headers.
// Anything after them is the harness's note, unless it is another numbered
// line, which then has to be the file's too.
func rcViewShows(content string, fileLines []string) bool {
	shown, next := false, 0
	for _, line := range strings.Split(content, "\n") {
		match := rcViewedLine.FindStringSubmatch(strings.TrimSuffix(line, "\r"))
		if match == nil {
			if next == 0 && !strings.HasPrefix(line, "[git: ") && !strings.HasPrefix(line, "[view] ") {
				return false
			}
			continue
		}
		number, err := strconv.Atoi(match[1])
		if err != nil || number < 1 || (next != 0 && number != next) {
			return false
		}
		next = number + 1
		text := ""
		if number <= len(fileLines) {
			text = strings.TrimSuffix(fileLines[number-1], "\r")
		}
		if match[2] != text {
			return false
		}
		shown = shown || strings.TrimSpace(text) != ""
	}
	return shown
}

// rcMarkOpened sets Opened on the files a view showed. A view's path is
// resolved against root, the directory the reviewer's paths start from, and
// compared with the exact path from gitRoot: a file of the same name in
// another directory or another checkout is not it. linesOf reads a file at the
// reviewed commit. A file the change deletes cannot have been opened.
func rcMarkOpened(files []rcFinderFile, views []rcView, root, gitRoot string, linesOf func(path string) ([]string, bool)) []rcFinderFile {
	contents := make(map[string][]string, len(views))
	for _, view := range views {
		path := view.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		path = rcResolvedPath(path)
		contents[path] = append(contents[path], view.Content)
	}
	base := rcResolvedPath(gitRoot)
	marked := make([]rcFinderFile, len(files))
	for i, file := range files {
		file.Opened = false
		answers := contents[filepath.Join(base, filepath.FromSlash(file.Path))]
		if len(answers) > 0 && !file.Deleted {
			if lines, found := linesOf(file.Path); found {
				for _, answer := range answers {
					file.Opened = file.Opened || rcViewShows(answer, lines)
				}
			}
		}
		marked[i] = file
	}
	return marked
}

// rcResolvedPath is path, cleaned, with the links in its directory followed.
// The last element is kept: a link is a file of its own to git. A directory
// that does not exist is left as it is spelled.
func rcResolvedPath(path string) string {
	path = filepath.Clean(path)
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return path
	}
	return filepath.Join(dir, filepath.Base(path))
}
