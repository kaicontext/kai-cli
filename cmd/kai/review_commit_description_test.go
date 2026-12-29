package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

func rcTextResponse(s string) provider.Response {
	return provider.Response{Parts: []message.ContentPart{message.TextContent{Text: s}}}
}

func TestDescriptionIsAskedForFromTheChangeAlone(t *testing.T) {
	var got provider.Request
	p := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		got = req
		return rcTextResponse("```markdown\nAdds retries to the upload.\n\n#### Changes\n- `upload.go`: retry 3 times\n```"), nil
	}}
	d := rcStartDescription(context.Background(), p, "m", "Retry uploads\n\nThe CDN drops 1% of PUTs.", "diff --git a/upload.go", nil)(time.Second)
	if d != "Adds retries to the upload.\n\n#### Changes\n- `upload.go`: retry 3 times" {
		t.Errorf("description = %q", d)
	}
	user := got.Messages[0].Parts[0].(message.TextContent).Text
	if !strings.Contains(user, "The CDN drops 1% of PUTs.") || !strings.Contains(user, "diff --git a/upload.go") {
		t.Errorf("the call lacks the author's words or the diff:\n%s", user)
	}
	if got.ReasoningEffort != "" || got.MaxTokens < 2000 {
		t.Errorf("description call budget: effort %q, %d tokens — reasoning spends it all", got.ReasoningEffort, got.MaxTokens)
	}
	for _, rule := range []string{"Do not review it", "Never invent", "Never write an @-mention"} {
		if !strings.Contains(got.System, rule) {
			t.Errorf("system prompt lacks %q", rule)
		}
	}
}

func TestDescriptionFailureOrLatenessIsLeftOut(t *testing.T) {
	failing := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		return provider.Response{}, errors.New("upstream 500")
	}}
	if d := rcStartDescription(context.Background(), failing, "m", "x", "y", nil)(time.Second); d != "" {
		t.Errorf("failed call gave %q", d)
	}
	release := make(chan struct{})
	defer close(release)
	slow := rcChallengeProvider{send: func(ctx context.Context, _ provider.Request) (provider.Response, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return rcTextResponse("late"), nil
	}}
	start := time.Now()
	if d := rcStartDescription(context.Background(), slow, "m", "x", "y", nil)(50 * time.Millisecond); d != "" {
		t.Errorf("late description = %q", d)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("collecting a late description waited %s", time.Since(start))
	}
}

func TestCleanDescriptionBounds(t *testing.T) {
	line := "- a line of the change\n"
	d := rcCleanDescription(strings.Repeat(line, 400))
	if len(d) > rcDescriptionMaxBytes {
		t.Fatalf("overlong: %d bytes", len(d))
	}
	if !strings.HasSuffix(d, "- a line of the change") {
		t.Errorf("cut mid-line: ...%q", d[len(d)-30:])
	}
	// No newline to back up to: the cut lands on a character, not inside one.
	one := rcCleanDescription(strings.Repeat("€", rcDescriptionMaxBytes)) // 3 bytes: 4000 is not a boundary
	if !utf8.ValidString(one) || len(one) > rcDescriptionMaxBytes {
		t.Errorf("a one-line description was cut inside a character (%d bytes)", len(one))
	}
}

func TestDescriptionNeverMentions(t *testing.T) {
	d := rcCleanDescription("Pings @alice and @kai; keeps `@Injectable()` and `pkg/@scope/x`.")
	if strings.Contains(d, "@alice") || strings.Contains(d, "@kai") || !strings.Contains(d, "`@Injectable()`") {
		t.Errorf("description = %q", d)
	}
	if d := rcCleanDescription("unpaired ` then @alice"); strings.Contains(d, "@alice") {
		t.Errorf("unpaired backtick left a mention: %q", d)
	}
}

func TestDescriptionCutOffByTheTokenLimitIsLeftOut(t *testing.T) {
	p := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		r := rcTextResponse("Adds retries to the upload, and then")
		r.FinishReason = message.FinishReasonMaxTokens
		return r, nil
	}}
	if d := rcStartDescription(context.Background(), p, "m", "x", "y", nil)(time.Second); d != "" {
		t.Errorf("a truncated description was kept: %q", d)
	}
}

// The description is opt-in: with nothing turning it on the review never asks
// for one (no call, no cost), the bundle has none, and nothing is noted as a
// failed description. KAI_REVIEW_DESCRIPTION=on asks for it, and the rules
// file's setting beats that and rides the bundle as description_setting.
func TestDescriptionIsOptIn(t *testing.T) {
	type bundle struct {
		Description        *string   `json:"description"`
		DescriptionSetting *string   `json:"description_setting"`
		PartialReasons     *[]string `json:"partialReasons"`
	}
	for _, tc := range []struct {
		name, env, file string
		wantCall        bool
		wantSetting     string
	}{
		{name: "default off", wantCall: false},
		{name: "env off", env: "off", wantCall: false},
		{name: "env on", env: "on", wantCall: true},
		{name: "file off beats env on", env: "on", file: "description: off\n", wantCall: false, wantSetting: "off"},
		{name: "file on beats env off", env: "off", file: "description: true\n", wantCall: true, wantSetting: "on"},
		{name: "file on, no env", file: "description: on\n", wantCall: true, wantSetting: "on"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRcFakeModelServer(t, rcFakeScenario{Main: "review"})
			f.root = rcFakeRepo(t)
			rcFakeReviewEnv(t, f, "z-ai/glm-5.2", nil)
			t.Setenv("KAI_REVIEW_DESCRIPTION", tc.env)
			t.Setenv("KAI_REVIEW_PARTIAL", "record")
			if tc.file != "" {
				p := filepath.Join(t.TempDir(), "rules.yaml")
				if err := os.WriteFile(p, []byte(tc.file), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("KAI_REVIEW_RULES", p)
			}
			t.Cleanup(func() { rcActiveRules = nil })
			out, err := rcFakeRunReview(t)
			if err != nil {
				t.Fatalf("review: %v\n%s", err, out)
			}
			called := false
			for _, c := range f.Calls() {
				called = called || c.Step == rcFakeDescription
			}
			if called != tc.wantCall {
				t.Errorf("description call made = %v, want %v", called, tc.wantCall)
			}
			var b bundle
			if err := json.Unmarshal([]byte(out), &b); err != nil {
				t.Fatalf("bundle: %v\n%s", err, out)
			}
			if tc.wantCall != (b.Description != nil && *b.Description != "") {
				t.Errorf("bundle description = %v, want present = %v", b.Description, tc.wantCall)
			}
			got := ""
			if b.DescriptionSetting != nil {
				got = *b.DescriptionSetting
			}
			if got != tc.wantSetting || (tc.wantSetting == "" && b.DescriptionSetting != nil) {
				t.Errorf("description_setting = %v, want %q (omitted when empty)", b.DescriptionSetting, tc.wantSetting)
			}
			if b.PartialReasons != nil {
				for _, r := range *b.PartialReasons {
					if r == rcPartialDescriptionFailed {
						t.Errorf("partial reasons name %s: %v", r, *b.PartialReasons)
					}
				}
			}
		})
	}
}
