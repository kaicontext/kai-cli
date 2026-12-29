package errors

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	stderr "errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"kai/api/provider"
	"kai/api/telemetry"

	engine "github.com/kaicontext/kai-engine/telemetry"
)

// captureOutbound sends every connection the telemetry client opens to a local
// server, whatever host it asks for, and returns the request bodies. Nothing
// reaches PostHog.
func captureOutbound(t *testing.T, setting string, send func()) [][]byte {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KAI_TELEMETRY", setting)

	var mu sync.Mutex
	var bodies [][]byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in io.Reader = r.Body
		if r.URL.Query().Get("compression") == "gzip" {
			zr, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Errorf("reading the request: %v", err)
				return
			}
			in = zr
		}
		body, _ := io.ReadAll(in)
		mu.Lock()
		bodies = append(bodies, append([]byte(r.URL.String()+"\n"), body...))
		mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()

	engine.Close() // a client made earlier would not use this transport
	old := http.DefaultTransport
	http.DefaultTransport = &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // the local server above
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}
	defer func() { http.DefaultTransport = old }()

	send()
	engine.Close() // flushes
	mu.Lock()
	defer mu.Unlock()
	return bodies
}

// sentProperties is the properties of the one error_seen event in bodies.
func sentProperties(t *testing.T, bodies [][]byte) map[string]any {
	t.Helper()
	if len(bodies) != 1 {
		t.Fatalf("got %d requests, want 1", len(bodies))
	}
	_, body, _ := bytes.Cut(bodies[0], []byte("\n"))
	var req struct {
		Batch []struct {
			Event      string         `json:"event"`
			Properties map[string]any `json:"properties"`
		} `json:"batch"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("request is not JSON: %v\n%s", err, body)
	}
	if len(req.Batch) != 1 || req.Batch[0].Event != "error_seen" {
		t.Fatalf("want one error_seen event, got %s", body)
	}
	return req.Batch[0].Properties
}

// Synthetic values of every kind an error can carry. None may be sent.
const (
	fakePath   = "/Users/synthetic-person/secret-project/billing/charge.go"
	fakeToken  = "sk-synthetic-0123456789abcdef"
	fakeCode   = "func chargeSyntheticCustomer(amount int)"
	fakeURL    = "https://synthetic-user:synthetic-pass@internal.example.test/repo.git?key=abc"
	fakePrompt = "rewrite the synthetic payroll exporter"
)

var fakes = []string{
	fakePath, "synthetic-person", "secret-project", "charge.go", fakeToken, fakeCode,
	"chargeSyntheticCustomer", fakeURL, "synthetic-pass", "internal.example.test",
	fakePrompt, "payroll", "synthetic",
}

func TestReport_SendsOnlyTheCategory(t *testing.T) {
	all := strings.Join([]string{fakePath, fakeToken, fakeCode, fakeURL, fakePrompt}, " | ")
	cases := []struct {
		name string
		ue   UserError
		want string
	}{
		{"unrecognized error", Classify(stderr.New("open " + all)), "internal.unknown"},
		// These three copy the raw error into Headline, Detail or Action.
		{"build regression", Classify(stderr.New("the change broke the build: " + all + "\n" + all)), "gate.build_regression"},
		{"two projects", Classify(stderr.New("orchestrator: working directory and graph DB don't agree " + all + "\n" + all)), "config.multiroot_divergence"},
		{"spend cap", Classify(&provider.CapExceededError{Message: all, BYOMHint: all}), "api.cap_exceeded"},
		{"provider auth", Classify(stderr.New("openai provider: 401 unauthorized " + all)), "auth.openai"},
		{"kind made from an error", UserError{Kind: "tool." + all, Severity: Warn}, "internal.unknown"},
		{"every field set", UserError{
			Kind: "sqlite.locked", Headline: all, Detail: all, Action: all, LogContext: all,
			Context: map[string]any{"mode": all, all: "x", "nested": map[string]any{"p": all}},
		}, "sqlite.locked"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			if err := os.MkdirAll(filepath.Join(ws, ".kai"), 0o755); err != nil {
				t.Fatal(err)
			}
			bodies := captureOutbound(t, "1", func() { Report(ws, tc.ue, true) })
			props := sentProperties(t, bodies)

			for _, f := range fakes {
				if bytes.Contains(bytes.ToLower(bodies[0]), []byte(strings.ToLower(f))) {
					t.Errorf("sent %q:\n%s", f, bodies[0])
				}
			}
			if props["kind"] != tc.want {
				t.Errorf("kind = %v, want %s", props["kind"], tc.want)
			}
			if props["headline"] != "" || props["raw_message"] != "" {
				t.Errorf("headline and raw_message must be empty: %v", props)
			}
			// A field nobody has looked at fails here, not on a customer's machine.
			var extra []string
			for k := range props {
				switch k {
				case "kind", "headline", "raw_message", "auto_repaired", "severity", "kai_version", "os", "arch", "ts":
				default:
					if !strings.HasPrefix(k, "$") { // the PostHog library's own
						extra = append(extra, k)
					}
				}
			}
			sort.Strings(extra)
			if len(extra) > 0 {
				t.Errorf("unexpected fields sent: %v", extra)
			}

			// The full error is still in the local log.
			local, err := os.ReadFile(filepath.Join(ws, ".kai", "errors.log"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.ue.LogContext != "" && !bytes.Contains(local, []byte(fakePath)) {
				t.Errorf("errors.log lost the raw error: %s", local)
			}
		})
	}
}

func TestReport_SendsNothingWhenTelemetryIsOff(t *testing.T) {
	bodies := captureOutbound(t, "0", func() { Report("", Classify(stderr.New("boom")), false) })
	if len(bodies) != 0 {
		t.Errorf("sent %d requests with telemetry off", len(bodies))
	}
}

// Every kind Classify can return is on the list, so none is silently reported
// as unknown.
func TestEveryClassifiedKindIsAnErrorCategory(t *testing.T) {
	src, err := os.ReadFile("classify.go")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`Kind:\s+"([a-z_]+\.[a-z_]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(found) < 20 {
		t.Fatalf("found only %d kinds in classify.go; has its shape changed?", len(found))
	}
	for _, m := range found {
		if telemetry.ErrorCategory(m[1]) != m[1] {
			t.Errorf("%s is not in api/telemetry/error_report.go", m[1])
		}
	}
}

// Nothing outside api/telemetry calls the engine's ReportError, which sends
// whatever text it is given.
func TestOnlyTheAllowlistCallsTheEngineReporter(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	calls := regexp.MustCompile(`\b(\w+)\.ReportError\b`)
	const enginePath = `"github.com/kaicontext/kai-engine/telemetry"`
	checked := 0
	for _, dir := range []string{"api", "cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			checked++
			rel, _ := filepath.Rel(root, p)
			if filepath.ToSlash(rel) != "api/telemetry/error_report.go" && bytes.Contains(b, []byte(enginePath)) && calls.Match(b) {
				t.Errorf("%s calls the engine's ReportError; use kai/api/telemetry", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked < 50 {
		t.Fatalf("scanned only %d files", checked)
	}
}
