package main

// review_commit_changed_files.go — the changed files by git's own identity.
//
// The diff's text and --numstat both spell some names in their own way: a
// rename as "dir/{old.go => new.go}", a name with a space or a non-ASCII
// letter quoted. git diff --raw -z gives every path byte for byte, with the
// path a rename came from, the file's mode and its content's id on both sides.
// The finder's list (review_commit_finder_files.go) is checked against it, so
// a file is only listed under the name it has in the repository.

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/kaicontext/kai-engine/finding"
)

// rcBlob is one side of a changed file: git's mode and object id. Both are
// zeros on the side where the file does not exist.
type rcBlob struct {
	Mode, ID string
}

func (b rcBlob) exists() bool {
	return strings.Trim(b.Mode, "0") != ""
}

// rcChangedFile is one changed file as git diff --raw -z names it.
type rcChangedFile struct {
	Path string
	// From is the path a rename or copy came from, "" for any other change.
	From     string
	Old, New rcBlob
}

func (f rcChangedFile) deleted() bool { return !f.New.exists() }

// rcChangedFiles asks git which files base...ref changes, or ref alone without
// a base: the same range as rcCommitDiff and rcCommitDiffStat, in their order.
func rcChangedFiles(base, ref string) ([]rcChangedFile, error) {
	args := []string{"--no-pager", "show", "--raw", "-z", "--no-abbrev", "--format=", ref}
	if strings.TrimSpace(base) != "" {
		args = []string{"--no-pager", "diff", "--raw", "-z", "--no-abbrev", base + "..." + ref}
	}
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("listing the changed files: %w", err)
	}
	return rcParseChangedFiles(string(out))
}

// rcParseChangedFiles reads git's raw format with -z: ":oldmode newmode oldid newid
// status", then the path, or a rename's or copy's two paths, each ended by a
// NUL.
func rcParseChangedFiles(out string) ([]rcChangedFile, error) {
	var files []rcChangedFile
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(fields) == 1 && fields[0] == "" {
		return nil, nil
	}
	for len(fields) > 0 {
		meta := strings.Fields(strings.TrimPrefix(fields[0], ":"))
		// Two colons are a merge commit's combined form.
		if !strings.HasPrefix(fields[0], ":") || strings.HasPrefix(fields[0], "::") || len(meta) != 5 {
			return nil, errors.New("git's list of changed files is not in the expected form")
		}
		file := rcChangedFile{Old: rcBlob{meta[0], meta[2]}, New: rcBlob{meta[1], meta[3]}}
		paths := 1
		if strings.HasPrefix(meta[4], "R") || strings.HasPrefix(meta[4], "C") {
			paths = 2
		}
		if len(fields) < 1+paths || fields[1] == "" || fields[paths] == "" {
			return nil, errors.New("git's list of changed files ends early")
		}
		file.Path = fields[paths]
		if paths == 2 {
			file.From = fields[1]
		}
		files = append(files, file)
		fields = fields[1+paths:]
	}
	return files, nil
}

// rcIdentifyFinderFiles checks the finder's list against git's changed files
// and gives each entry its identity: the path a rename came from, and the name
// the bundle's diff.files has for it. listed is diff.files, in git's order. An
// error means the three do not describe the same files.
func rcIdentifyFinderFiles(files []rcFinderFile, changed []rcChangedFile, listed []finding.DiffFile) ([]rcFinderFile, error) {
	if len(files) != len(changed) || len(files) != len(listed) {
		return nil, fmt.Errorf("%d files in the diff, %d changed and %d counted", len(files), len(changed), len(listed))
	}
	byPath := make(map[string]rcFinderFile, len(files))
	for _, file := range files {
		byPath[file.Path] = file
	}
	identified := make([]rcFinderFile, 0, len(changed))
	for i, change := range changed {
		file, found := byPath[change.Path]
		if !found || file.Deleted != change.deleted() {
			return nil, fmt.Errorf("%q is not in the diff as git changes it", change.Path)
		}
		delete(byPath, change.Path)
		file.From = change.From
		if listed[i].Path != change.Path {
			if change.From == "" && !rcNumstatRespells(change.Path) {
				return nil, fmt.Errorf("%q is counted as %q", change.Path, listed[i].Path)
			}
			file.Listed = listed[i].Path
		}
		identified = append(identified, file)
	}
	return identified, nil
}

// rcNumstatRespells reports whether --numstat, read up to its first space, can
// give an unrenamed path another name: one with a space in it, or one git
// quotes.
func rcNumstatRespells(path string) bool {
	return strings.ContainsFunc(path, func(char rune) bool {
		return char <= ' ' || char == '"' || char == '\\' || char >= 0x7f
	})
}

// rcFinderFilesOf completes the list rcSplitCommitDiff made for a cut diff:
// identities, and which files are verified assets. A list that does not match
// git's changed files comes back empty, which says the diff was cut and
// nothing more, with the reason as the error.
func rcFinderFilesOf(base, ref string, files []rcFinderFile, listed []finding.DiffFile) ([]rcFinderFile, error) {
	changed, err := rcChangedFiles(base, ref)
	if err != nil {
		return []rcFinderFile{}, err
	}
	identified, err := rcIdentifyFinderFiles(files, changed, listed)
	if err != nil {
		return []rcFinderFile{}, err
	}
	rcMarkAssets(identified, changed)
	return identified, nil
}

// rcMarkOpened sets Opened on the files a tool call named. A read is resolved
// against root, the directory the reviewer's paths start from, and compared
// with the exact path from gitRoot: a file of the same name in another
// directory or another checkout is not it. A file the change deletes cannot
// have been opened.
func rcMarkOpened(files []rcFinderFile, filesRead []string, root, gitRoot string) []rcFinderFile {
	read := make(map[string]bool, len(filesRead))
	for _, path := range filesRead {
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		read[rcResolvedPath(path)] = true
	}
	base := rcResolvedPath(gitRoot)
	marked := make([]rcFinderFile, len(files))
	for i, file := range files {
		file.Opened = !file.Deleted && read[filepath.Join(base, filepath.FromSlash(file.Path))]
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
