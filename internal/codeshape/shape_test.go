package codeshape

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// shapeCase is one piece of code and what the scanner and the ban make of
// it. testdata/shape_cases.json is written by kai-server's copy of the
// scanner (kailab-control/internal/api, TestShapeCases), so passing it is
// what keeps the two in step. Change it there and copy it here.
type shapeCase struct {
	Name string `json:"name"`
	Ext  string `json:"ext"`
	// Lines are read first, then Prose, then the ban is taken and the
	// rewrites are checked against it.
	Lines        []string `json:"lines"`
	Prose        []string `json:"prose"`
	RewriteCode  []string `json:"rewrite_code"`
	RewriteProse []string `json:"rewrite_prose"`

	WantLines        []string `json:"want_lines"`
	WantProse        []string `json:"want_prose"`
	WantBan          []string `json:"want_ban"`
	WantRewriteCode  []string `json:"want_rewrite_code"`
	WantRewriteProse []string `json:"want_rewrite_prose"`
}

func loadShapeCases(t *testing.T) []shapeCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/shape_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []shapeCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("no cases")
	}
	return doc.Cases
}

func TestShapeCasesMatchTheServerScanner(t *testing.T) {
	for _, shapeCase := range loadShapeCases(t) {
		shape := New()
		var gotLines, gotProse, gotCode, gotRewriteProse []string
		for _, line := range shapeCase.Lines {
			gotLines = append(gotLines, shape.Line(line, shapeCase.Ext))
		}
		for _, text := range shapeCase.Prose {
			gotProse = append(gotProse, shape.Prose(text))
		}
		ban := shape.Ban()
		// The server's list holds each text on one line.
		gotBan := ban.List()
		for i, banned := range gotBan {
			gotBan[i] = strings.Join(strings.Fields(banned), " ")
		}
		for _, code := range shapeCase.RewriteCode {
			gotCode = append(gotCode, ban.Code(code))
		}
		for _, text := range shapeCase.RewriteProse {
			gotRewriteProse = append(gotRewriteProse, ban.Prose(text))
		}
		for what, pair := range map[string][2][]string{
			"lines":         {gotLines, shapeCase.WantLines},
			"prose":         {gotProse, shapeCase.WantProse},
			"ban":           {gotBan, shapeCase.WantBan},
			"rewrite code":  {gotCode, shapeCase.WantRewriteCode},
			"rewrite prose": {gotRewriteProse, shapeCase.WantRewriteProse},
		} {
			if !reflect.DeepEqual(pair[0], pair[1]) {
				t.Errorf("%s, %s:\n got %q\nwant %q", shapeCase.Name, what, pair[0], pair[1])
			}
		}
	}
}

// Whatever the cases file says, no text a line carries survives in its shape.
func TestShapeOfALineHoldsNoneOfItsText(t *testing.T) {
	secrets := []string{"sk_live_abc123", "acme", "Acme", "hunter2", "STRIPE_SECRET", "abcdef123456"}
	for _, shapeCase := range loadShapeCases(t) {
		shape := New()
		for _, line := range shapeCase.Lines {
			shaped := shape.Line(line, shapeCase.Ext)
			for _, secret := range secrets {
				if strings.Contains(shaped, secret) {
					t.Errorf("%s: the shape of %q holds %q: %s", shapeCase.Name, line, secret, shaped)
				}
			}
		}
	}
}

func TestSameNameSamePlaceholderAcrossLines(t *testing.T) {
	shape := New()
	first := shape.Line("total := count + offset", ".go")
	second := shape.Line("return total, offset", ".go")
	if first != "v1 := v2 + v3" || second != "return v1, v3" {
		t.Errorf("got %q then %q", first, second)
	}
}

func TestIsProse(t *testing.T) {
	if !IsProse(".md") || !IsProse(".MD") || IsProse(".go") || IsProse("") {
		t.Error("IsProse is wrong about .md, .MD, .go or no extension")
	}
}

// A ban read before any line holds nothing, and replaces nothing.
func TestEmptyBanLeavesTextAlone(t *testing.T) {
	ban := New().Ban()
	if len(ban.List()) != 0 {
		t.Errorf("an empty ban lists %q", ban.List())
	}
	if got := ban.Code("client.Post(url)"); got != "client.Post(url)" {
		t.Errorf("an empty ban changed code to %q", got)
	}
}
