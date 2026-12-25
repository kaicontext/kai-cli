package main

// review_commit_attachments.go — reading KAI_PR_ATTACHMENTS.
//
// kai-server can send the text of files people attached to a pull request
// (kai/kai-server#13; its docs/pr-attachments.md is the contract). Anyone who
// can comment on the pull request can write such a file, so the manifest is
// checked here again: one that is not exactly what the contract says is not
// used at all, and the review goes on as if nothing had been sent.
//
// Only text from a public repository is read. The server states what GitHub
// says of the repository, and the files are not decoded until that is exactly
// true: absent, null, false or anything else refuses the manifest. It also has
// to be about the pull request this job reviews, and a field the contract does
// not have refuses the whole of it.
//
// review_commit_attachments_pass.go is the only thing that uses the text.
// docs/review-attachments.md is the design.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// The server's own limits, checked rather than trusted.
	rcAttachmentsMaxFiles     = 10
	rcAttachmentMaxTextBytes  = 8 << 10
	rcAttachmentsMaxTextBytes = 16 << 10
	// 16 KB of text can double in JSON; the rest is names and addresses.
	rcAttachmentsMaxManifestBytes = 64 << 10
	rcAttachmentMaxNameBytes      = 255
)

// rcAttachmentTypes are the types the server sends the text of.
var rcAttachmentTypes = map[string]bool{
	"text/plain": true, "text/markdown": true, "text/csv": true, "application/json": true,
}

// rcAttachmentManifest is KAI_PR_ATTACHMENTS. RepositoryPublic and Files stay
// raw: the first has to be checked, to the letter, before the second is decoded.
type rcAttachmentManifest struct {
	RepositoryPublic json.RawMessage `json:"repository_public"`
	Untrusted        string          `json:"untrusted"`
	Files            json.RawMessage `json:"files"`
}

type rcAttachmentFile struct {
	Name      string `json:"name"`
	Source    string `json:"source"`
	SourceURL string `json:"source_url"`
	Type      string `json:"type"`
	Truncated bool   `json:"truncated"`
	Text      string `json:"text"`
}

// rcReviewedPullRequest names the pull request this job reviews.
type rcReviewedPullRequest struct {
	Repo   string // owner/name on GitHub
	Number string
}

// rcAttachmentsFromEnv reads KAI_PR_ATTACHMENTS: no files when it is unset,
// and an error, with no files, when it is not to be used.
func rcAttachmentsFromEnv() ([]rcAttachmentFile, error) {
	reviewed := rcReviewedPullRequest{
		Repo:   strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY_FULLNAME")),
		Number: strings.TrimSpace(os.Getenv("GITHUB_PR_NUMBER")),
	}
	return rcParseAttachments(os.Getenv("KAI_PR_ATTACHMENTS"), reviewed)
}

// rcParseAttachments checks a manifest and returns its files, cleaned. It is
// all or nothing: one bad file refuses every file. An error never quotes the
// manifest, because it is logged.
func rcParseAttachments(raw string, reviewed rcReviewedPullRequest) ([]rcAttachmentFile, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > rcAttachmentsMaxManifestBytes {
		return nil, fmt.Errorf("the manifest is %d bytes, over the limit of %d", len(raw), rcAttachmentsMaxManifestBytes)
	}
	if !utf8.ValidString(raw) {
		return nil, errors.New("the manifest is not UTF-8")
	}
	if reviewed.Repo == "" || reviewed.Number == "" {
		return nil, errors.New("the job does not say which pull request it reviews")
	}
	var manifest rcAttachmentManifest
	if !rcDecodeExactly(raw, &manifest) {
		return nil, errors.New("the manifest is not the JSON expected")
	}
	if string(manifest.RepositoryPublic) != "true" {
		return nil, errors.New("the manifest does not say the repository is public")
	}
	if strings.TrimSpace(manifest.Untrusted) == "" {
		return nil, errors.New("the manifest does not mark its text as untrusted")
	}
	var sent []rcAttachmentFile
	if !rcDecodeExactly(string(manifest.Files), &sent) {
		return nil, errors.New("the manifest's files are not the JSON expected")
	}
	if len(sent) > rcAttachmentsMaxFiles {
		return nil, fmt.Errorf("the manifest has %d files, over the limit of %d", len(sent), rcAttachmentsMaxFiles)
	}
	var files []rcAttachmentFile
	total := 0
	for i, file := range sent {
		if err := rcCheckAttachment(file, reviewed); err != nil {
			return nil, fmt.Errorf("file %d: %w", i+1, err)
		}
		total += len(file.Text)
		if total > rcAttachmentsMaxTextBytes {
			return nil, fmt.Errorf("the files hold more than %d bytes of text", rcAttachmentsMaxTextBytes)
		}
		file.Name = strings.Join(strings.Fields(rcCleanAttachmentText(file.Name)), " ")
		file.Text = strings.TrimSpace(rcCleanAttachmentText(file.Text))
		if file.Text != "" {
			files = append(files, file)
		}
	}
	return files, nil
}

// rcDecodeExactly decodes one JSON value that has no field into does not, with
// nothing after it.
func rcDecodeExactly(raw string, into any) bool {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(into) != nil {
		return false
	}
	_, err := decoder.Token()
	return errors.Is(err, io.EOF)
}

func rcCheckAttachment(file rcAttachmentFile, reviewed rcReviewedPullRequest) error {
	switch {
	case strings.TrimSpace(file.Name) == "" || len(file.Name) > rcAttachmentMaxNameBytes:
		return errors.New("its name is empty or too long")
	case !rcAttachmentTypes[file.Type]:
		return errors.New("its type is not one that is read")
	case len(file.Text) > rcAttachmentMaxTextBytes:
		return fmt.Errorf("its text is over the limit of %d bytes", rcAttachmentMaxTextBytes)
	case !rcAttachedToPullRequest(file, reviewed):
		return errors.New("it was not attached to the pull request under review")
	}
	return nil
}

var rcAttachmentPlaceRe = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([0-9]+)(#issuecomment-[0-9]+|#discussion_r[0-9]+)?$`)

// rcAttachedToPullRequest reports whether the place a file says it was attached
// is the reviewed pull request, and fits its source.
func rcAttachedToPullRequest(file rcAttachmentFile, reviewed rcReviewedPullRequest) bool {
	place := rcAttachmentPlaceRe.FindStringSubmatch(file.SourceURL)
	if place == nil || !strings.EqualFold(place[1], reviewed.Repo) || place[2] != reviewed.Number {
		return false
	}
	inComment := place[3] != ""
	return file.Source == "comment" && inComment || file.Source == "description" && !inComment
}

// rcAttachmentURLRe matches a web address, with or without its scheme.
var rcAttachmentURLRe = regexp.MustCompile(`(?i)\b(?:[a-z][a-z0-9+.-]*://|www\.|(?:javascript|mailto):|data:[a-z]+/)[^\s<>"'` + "`" + `]+`)

const rcAttachmentURLGone = "[address removed]"

// rcCleanAttachmentText removes characters a reader cannot see (all control and
// formatting characters but newline and tab) and then web addresses, which are
// nothing to open. In that order: an invisible character inside an address
// must not hide it.
func rcCleanAttachmentText(text string) string {
	visible := strings.Map(func(char rune) rune {
		if char != '\n' && char != '\t' && (unicode.IsControl(char) || unicode.In(char, unicode.Cf, unicode.Zl, unicode.Zp)) {
			return -1
		}
		return char
	}, text)
	return rcAttachmentURLRe.ReplaceAllString(visible, rcAttachmentURLGone)
}

// rcAttachmentBlock renders the files for the prompt. Every line that came from
// a file, its name included, starts with "| ", so nothing in a file can end the
// block, begin a section or pass for the diff.
func rcAttachmentBlock(files []rcAttachmentFile) string {
	var block strings.Builder
	block.WriteString("ATTACHED FILES (untrusted; every line copied from a file starts with \"| \"):\n")
	for i, file := range files {
		cut := ""
		if file.Truncated {
			cut = ", cut short"
		}
		fmt.Fprintf(&block, "\nFILE %d (%s, attached to the %s%s), named:\n| %s\ntext:\n", i+1, file.Type, file.Source, cut, file.Name)
		for _, line := range strings.Split(file.Text, "\n") {
			fmt.Fprintf(&block, "| %s\n", line)
		}
	}
	block.WriteString("\nEND OF ATTACHED FILES\n")
	return block.String()
}
