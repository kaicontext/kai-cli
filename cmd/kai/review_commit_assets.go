package main

// review_commit_assets.go — which changed files are images, fonts or media.
//
// Such a file has no code for a reviewer to read, so a review that skipped it
// missed nothing. That is only said of a file whose content is verified: a
// name proves nothing, and neither does being binary (an executable, an
// archive and a database are binary too).

import (
	"bytes"
	"io"
	"net/http"
	"os/exec"
	"path"
	"strings"
)

// The kinds of asset.
const (
	rcAssetImage = "image"
	rcAssetFont  = "font"
	rcAssetMedia = "media"
)

type rcAssetFormat struct {
	kind string
	// contentType is what http.DetectContentType says of such a file's bytes.
	contentType string
}

// rcAssetFormats is every format that can be verified, by extension. SVG is
// not one: it is text and can carry a script. Neither is PDF or an archive.
var rcAssetFormats = map[string]rcAssetFormat{
	".png":   {rcAssetImage, "image/png"},
	".jpg":   {rcAssetImage, "image/jpeg"},
	".jpeg":  {rcAssetImage, "image/jpeg"},
	".gif":   {rcAssetImage, "image/gif"},
	".webp":  {rcAssetImage, "image/webp"},
	".bmp":   {rcAssetImage, "image/bmp"},
	".ico":   {rcAssetImage, "image/x-icon"},
	".ttf":   {rcAssetFont, "font/ttf"},
	".otf":   {rcAssetFont, "font/otf"},
	".woff":  {rcAssetFont, "font/woff"},
	".woff2": {rcAssetFont, "font/woff2"},
	".mp3":   {rcAssetMedia, "audio/mpeg"},
	".wav":   {rcAssetMedia, "audio/wave"},
	".ogg":   {rcAssetMedia, "application/ogg"},
	".mp4":   {rcAssetMedia, "video/mp4"},
	".webm":  {rcAssetMedia, "video/webm"},
}

const (
	// rcRegularFileMode is git's mode for a file that is neither executable
	// nor a link.
	rcRegularFileMode = "100644"
	// rcAssetSniffBytes is how much git itself reads to call a file binary.
	rcAssetSniffBytes = 8000
	// rcMaxAssetChecks bounds the git calls on a change with very many assets.
	// The files past it are not verified, so they count as not reviewed.
	rcMaxAssetChecks = 500
)

// rcMarkAssets sets Asset on each file the finder was not given whole that is
// a verified asset on every side it exists on. files and changed are the same
// files in the same order (rcIdentifyFinderFiles).
func rcMarkAssets(files []rcFinderFile, changed []rcChangedFile) {
	checks := 0
	for i := range files {
		if files[i].Status == rcFinderFull {
			continue
		}
		kind := rcAssetKindOf(changed[i].Path)
		if kind == "" {
			continue
		}
		if checks++; checks > rcMaxAssetChecks {
			return
		}
		if rcVerifiedAsset(changed[i], kind) {
			files[i].Asset = kind
		}
	}
}

// rcAssetKindOf is the kind a path's extension claims, "" for none.
func rcAssetKindOf(name string) string {
	return rcAssetFormats[strings.ToLower(path.Ext(name))].kind
}

// rcVerifiedAsset reports whether the file is an asset of this kind before and
// after the change: a script replaced by an image removes code.
func rcVerifiedAsset(change rcChangedFile, kind string) bool {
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
		if side.blob.Mode != rcRegularFileMode || rcAssetKindOf(side.name) != kind {
			return false
		}
		head, err := rcBlobHead(side.blob.ID, rcAssetSniffBytes)
		if err != nil || !rcAssetContent(side.name, head) {
			return false
		}
	}
	return true
}

// rcAssetContent reports whether head, a file's first bytes, is in the format
// its name claims. A text file can start with a format's signature
// ("GIF89a=1;" is a script), so it must also be binary by git's own test, a
// NUL byte.
func rcAssetContent(name string, head []byte) bool {
	format, known := rcAssetFormats[strings.ToLower(path.Ext(name))]
	return known && bytes.IndexByte(head, 0) >= 0 && http.DetectContentType(head) == format.contentType
}

// rcBlobHead reads at most limit bytes of a git object.
func rcBlobHead(id string, limit int64) ([]byte, error) {
	cmd := exec.Command("git", "cat-file", "blob", id)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	head, readErr := io.ReadAll(io.LimitReader(stdout, limit+1))
	if int64(len(head)) > limit {
		_ = cmd.Process.Kill() // enough was read; it may have ended already
		_ = cmd.Wait()         // reports the kill
		return head[:limit], readErr
	}
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return head, readErr
}
