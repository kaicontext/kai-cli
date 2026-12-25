package main

// review_commit_assets.go — which changed files are images, fonts or media.
//
// Such a file has no code for a reviewer to read, so a review that skipped it
// missed nothing. That is only said of a file whose whole content was checked
// (internal/assetfile): a name proves nothing, neither does a format's
// signature, and neither does being binary. Any doubt, and the file counts as
// one to review.

import (
	"io"
	"os/exec"

	"kai/internal/assetfile"
)

const (
	// rcRegularFileMode is git's mode for a file that is neither executable
	// nor a link.
	rcRegularFileMode = "100644"
	// rcMaxAssetBytes is the largest file checked, and rcMaxAssetTotalBytes
	// and rcMaxAssetReads bound the whole change's checks. A file past any of
	// them is not verified.
	rcMaxAssetBytes      = 8 << 20
	rcMaxAssetTotalBytes = 128 << 20
	rcMaxAssetReads      = 500
)

// rcAssetBudget is what is left of the change's checks.
type rcAssetBudget struct {
	reads int
	bytes int64
}

// rcMarkAssets sets Asset on each file the finder was not given whole that is
// a verified asset on every side it exists on. files and changed are the same
// files in the same order (rcIdentifyFinderFiles).
func rcMarkAssets(files []rcFinderFile, changed []rcChangedFile) {
	budget := &rcAssetBudget{reads: rcMaxAssetReads, bytes: rcMaxAssetTotalBytes}
	for i := range files {
		if files[i].Status != rcFinderFull {
			files[i].Asset = string(rcVerifiedAsset(changed[i], budget))
		}
	}
}

// rcVerifiedAsset is the file's kind when it is a sound asset of one kind
// before and after the change, assetfile.None otherwise: a script replaced by
// an image removes code.
func rcVerifiedAsset(change rcChangedFile, budget *rcAssetBudget) assetfile.Kind {
	kind := assetfile.Claimed(change.Path)
	before := change.From
	if before == "" {
		before = change.Path
	}
	for _, side := range []struct {
		name string
		blob rcBlob
	}{{before, change.Old}, {change.Path, change.New}} {
		if !side.blob.exists() {
			continue
		}
		if kind == assetfile.None || side.blob.Mode != rcRegularFileMode || assetfile.Claimed(side.name) != kind {
			return assetfile.None
		}
		data, read := rcReadBlob(side.blob.ID, budget)
		if !read || assetfile.Check(side.name, data) != kind {
			return assetfile.None
		}
	}
	return kind
}

// rcReadBlob reads a whole git object, false when it is larger than the budget
// allows or git fails.
func rcReadBlob(id string, budget *rcAssetBudget) ([]byte, bool) {
	limit := min(rcMaxAssetBytes, budget.bytes)
	if budget.reads <= 0 || limit <= 0 {
		return nil, false
	}
	budget.reads--
	cmd := exec.Command("git", "cat-file", "blob", id)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false
	}
	if err := cmd.Start(); err != nil {
		return nil, false
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, limit+1))
	budget.bytes -= int64(len(data))
	if int64(len(data)) > limit {
		_ = cmd.Process.Kill() // too large; it may have ended already
		_ = cmd.Wait()         // reports the kill
		return nil, false
	}
	waitErr := cmd.Wait()
	return data, readErr == nil && waitErr == nil
}
