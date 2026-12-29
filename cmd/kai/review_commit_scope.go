package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/kaicontext/kai-engine/boundary"
	"github.com/kaicontext/kai-engine/projects"
)

// rcReviewFolders narrows the discovered projects to what a grounded review
// reads: the repository under review, and the projects the user listed in a
// kai.projects.yaml of their own outside it. The boundary it returns is what
// the review's file reads go through; the caller closes it.
//
// Call it before Open: a project left out must not have its graph opened.
func rcReviewFolders(discovered *projects.Set, repository string) (*projects.Set, *boundary.Boundary, error) {
	reviewed, readable, err := discovered.Confine(repository)
	if err != nil {
		return nil, nil, fmt.Errorf("a deep review reads only %s and the projects you list yourself: %w (to use a .kai folder kept elsewhere, set KAI_DIR to it)", repository, err)
	}
	return reviewed, readable, nil
}

// rcOnDiskPath is dir as git spells it: links resolved and, on a file system
// that ignores case, in the case on disk. A shell keeps the spelling that was
// typed, and the same folder under two spellings would look like two. Outside
// a repository, or without git, only links are resolved.
func rcOnDiskPath(dir string) string {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel", "--show-prefix")
	cmd.Dir = dir
	if out, err := cmd.Output(); err == nil {
		root, prefix, _ := strings.Cut(strings.TrimRight(string(out), "\r\n"), "\n")
		if root = strings.TrimSuffix(root, "\r"); root != "" {
			return filepath.Join(filepath.FromSlash(root), filepath.FromSlash(prefix))
		}
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return dir
}

// rcLeftOutNote is the progress line for projects found nearby that the review
// does not read, listed or not, "" when there are none. Without it, a user who
// relied on one being read would see only a thinner review.
func rcLeftOutNote(discovered, reviewed *projects.Set) string {
	read := map[string]bool{}
	for _, project := range reviewed.Projects() {
		read[project.Path] = true
	}
	leftOut := 0
	for _, project := range discovered.Projects() {
		if !read[project.Path] {
			leftOut++
		}
	}
	if leftOut == 0 {
		return ""
	}
	return fmt.Sprintf("  %d other project(s) not read: a deep review reads this repository and the projects in your own kai.projects.yaml, outside any repository\n", leftOut)
}
