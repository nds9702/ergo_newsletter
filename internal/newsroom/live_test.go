package newsroom

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nds9702/ergo_newsletter/internal/events"
	"github.com/nds9702/ergo_newsletter/internal/llm"
)

const (
	analystIn, analystOut = 1000, 200
	editorIn, editorOut   = 800, 400
)

var idLine = regexp.MustCompile(`(?m)^\[([^\]]+)\]`)

// fakeBedrock stands in for the bedrock-runtime Converse endpoint. It records
// every request and answers like a model would: a JSON score line per item for
// the analyst prompt and a markdown briefing for the editor prompt.
type fakeBedrock struct {
	mu          sync.Mutex
	paths       []string
	bodies      []string
	auths       []string
	analystCall int
	editorCall  int
	failAnalyst bool
	failEditor  bool
}

func (f *fakeBedrock) handler(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	var req struct {
		System []struct{ Text string } `json:"system"`
		Msgs   []struct {
			Content []struct{ Text string } `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(data, &req)
	system, user := "", ""
	if len(req.System) > 0 {
		system = req.System[0].Text
	}
	if len(req.Msgs) > 0 && len(req.Msgs[0].Content) > 0 {
		user = req.Msgs[0].Content[0].Text
	}

	f.mu.Lock()
	f.paths = append(f.paths, r.URL.EscapedPath())
	f.bodies = append(f.bodies, string(data))
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	isAnalyst := strings.Contains(system, "news analyst")
	if isAnalyst {
		f.analystCall++
	} else {
		f.editorCall++
	}
	fail := (isAnalyst && f.failAnalyst) || (!isAnalyst && f.failEditor)
	f.mu.Unlock()

	if fail {
		w.WriteHeader(500)
		fmt.Fprint(w, `{"message":"internal failure"}`)
		return
	}
	var text string
	in, out := editorIn, editorOut
	if isAnalyst {
		in, out = analystIn, analystOut
		var lines []string
		for i, m := range idLine.FindAllStringSubmatch(user, -1) {
			lines = append(lines, fmt.Sprintf(`{"id":%q,"score":%d,"why":"fake model note"}`, m[1], 30+(i*7)%65))
		}
		text = strings.Join(lines, "\n")
	} else {
		text = "# Live briefing from the fake model\n\n1. First item. So what: act on it."
	}
	resp := map[string]any{
		"output": map[string]any{"message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"reasoningContent": map[string]any{"reasoningText": map[string]any{"text": "thinking about it"}}},
			map[string]any{"text": text},
		}}},
		"stopReason": "end_turn",
		"usage":      map[string]int{"inputTokens": in, "outputTokens": out, "totalTokens": in + out, "cacheReadInputTokens": 7},
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func startLive(t *testing.T, f *fakeBedrock, wrap func(llm.Client) llm.Client, o Options) *Newsroom {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	c, err := llm.NewBedrock(llm.Config{
		Region: "eu-central-1", ModelID: "global.amazon.ergo-1.0", APIKey: "ABSKtest-live-key", BaseURL: srv.URL,
		MaxAttempts: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	var m llm.Client = c
	if wrap != nil {
		m = wrap(m)
	}
	o.Model = m
	return start(t, o)
}

func TestLiveRunCallsOnlyErgoAndBooksBilledUsage(t *testing.T) {
	f := &fakeBedrock{}
	nr := startLive(t, f, nil, Options{})
	ch, cancel := nr.Hub.Subscribe()
	defer cancel()

	if m := nr.Hub.Snapshot().Mode; !m.Live || m.Model != "global.amazon.ergo-1.0" || m.Region != "eu-central-1" {
		t.Fatalf("mode = %+v", m)
	}
	if err := nr.Run("live-test"); err != nil {
		t.Fatal(err)
	}
	d := waitFor(t, ch, 20*time.Second, "live briefing", func(e events.Event) bool { return e.Kind == events.KindDigest })
	if d.Degraded {
		t.Fatalf("clean live run must not be degraded")
	}
	if !strings.Contains(d.Text, "Live briefing from the fake model") {
		t.Fatalf("briefing text must come from the model, got %q", d.Text)
	}
	if len(d.Items) != 10 {
		t.Fatalf("structured briefing has %d items, want 10", len(d.Items))
	}
	if got, want := d.Totals.TokensIn, 6*analystIn+editorIn; got != want {
		t.Fatalf("tokens in = %d, want the billed usage %d", got, want)
	}
	if got, want := d.Totals.TokensOut, 6*analystOut+editorOut; got != want {
		t.Fatalf("tokens out = %d, want the billed usage %d", got, want)
	}

	var usage int
	for _, l := range nr.Hub.Snapshot().Logs {
		if strings.HasPrefix(l.Text, "usage:") {
			usage++
			if !strings.Contains(l.Text, "cache read 7") || !strings.Contains(l.Text, "reasoning 17 chars") || !strings.Contains(l.Text, `stop "end_turn"`) {
				t.Errorf("usage line lacks diagnostics: %q", l.Text)
			}
		}
	}
	if usage != 7 {
		t.Errorf("usage log lines = %d, want one per model call (7)", usage)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.paths) != 7 || f.analystCall != 6 || f.editorCall != 1 {
		t.Fatalf("calls: %d total, %d analyst, %d editor; want 7, 6, 1", len(f.paths), f.analystCall, f.editorCall)
	}
	for i, p := range f.paths {
		if p != "/model/global.amazon.ergo-1.0/converse" {
			t.Errorf("call %d went to %q: only Amazon Ergo-1.0 may be called", i, p)
		}
		low := strings.ToLower(f.bodies[i] + p)
		if strings.Contains(low, "claude") || strings.Contains(low, "anthropic") {
			t.Errorf("call %d mentions a Claude or Anthropic model", i)
		}
		if f.auths[i] != "Bearer ABSKtest-live-key" {
			t.Errorf("call %d has wrong auth header", i)
		}
	}
}

func TestLiveAnalystOutageDegradesBriefingWithoutCrashLoop(t *testing.T) {
	f := &fakeBedrock{failAnalyst: true}
	nr := startLive(t, f, nil, Options{}) // default 14s deadline: the run must not need it
	ch, cancel := nr.Hub.Subscribe()
	defer cancel()
	if err := nr.Run("outage"); err != nil {
		t.Fatal(err)
	}
	// Failed batches are reported to the editor, so this must finish long before the deadline.
	d := waitFor(t, ch, 5*time.Second, "degraded briefing", func(e events.Event) bool { return e.Kind == events.KindDigest })
	if !d.Degraded {
		t.Fatal("a run whose analysts all failed must be degraded")
	}
	if got := nr.Hub.Snapshot().Totals.Restarts; got != 0 {
		t.Fatalf("failed model calls must not crash and restart agents against a paid API, restarts = %d", got)
	}
	if d.Totals.TokensIn != 0 {
		t.Fatalf("failed calls bill nothing, tokens in = %d", d.Totals.TokensIn)
	}
}

func TestLiveEditorFailureStillPublishesFromScores(t *testing.T) {
	f := &fakeBedrock{failEditor: true}
	nr := startLive(t, f, nil, Options{})
	ch, cancel := nr.Hub.Subscribe()
	defer cancel()
	if err := nr.Run("editor-down"); err != nil {
		t.Fatal(err)
	}
	d := waitFor(t, ch, 20*time.Second, "fallback briefing", func(e events.Event) bool { return e.Kind == events.KindDigest })
	if !d.Degraded || len(d.Items) != 10 || !strings.Contains(d.Text, "Degraded run") {
		t.Fatalf("want a degraded 10 item briefing from scores, got degraded=%v items=%d", d.Degraded, len(d.Items))
	}
	if d.Totals.TokensIn != 6*analystIn {
		t.Fatalf("only the analyst usage should be billed, got %d", d.Totals.TokensIn)
	}
}

func TestLiveBudgetStopsTheEditorCall(t *testing.T) {
	f := &fakeBedrock{}
	// Six analyst calls cost far more than this, so the editor call is refused.
	nr := startLive(t, f, func(c llm.Client) llm.Client { return llm.WithBudget(c, 0.001) }, Options{})
	ch, cancel := nr.Hub.Subscribe()
	defer cancel()
	if err := nr.Run("budget"); err != nil {
		t.Fatal(err)
	}
	d := waitFor(t, ch, 5*time.Second, "budget-limited briefing", func(e events.Event) bool { return e.Kind == events.KindDigest })
	if !d.Degraded {
		t.Fatal("a run stopped by the spending limit must be degraded")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.editorCall != 0 {
		t.Fatalf("editor call reached the API after the budget was spent (%d calls)", f.editorCall)
	}
}
