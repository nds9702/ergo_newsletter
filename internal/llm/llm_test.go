package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "ABSKtest-secret-key-0123456789"

func newTestClient(t *testing.T, h http.HandlerFunc, mod func(*Config)) (*Bedrock, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg := Config{
		Region: "eu-central-1", ModelID: "global.amazon.ergo-1.0", APIKey: testKey, BaseURL: srv.URL,
		Sleep: func(context.Context, time.Duration) error { return nil },
	}
	if mod != nil {
		mod(&cfg)
	}
	b, err := NewBedrock(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return b, srv
}

func okBody(text string, in, out int) string {
	return fmt.Sprintf(`{"output":{"message":{"role":"assistant","content":[{"reasoningContent":{"reasoningText":{"text":"hidden"}}},{"text":%q}]}},"stopReason":"end_turn","usage":{"inputTokens":%d,"outputTokens":%d,"totalTokens":%d}}`, text, in, out, in+out)
}

func TestValidateModelID(t *testing.T) {
	good := []string{"amazon.ergo-1.0", "global.amazon.ergo-1.0", "us.amazon.ergo-1.0", "global.amazon.ergo-1.1"}
	for _, id := range good {
		if err := ValidateModelID(id); err != nil {
			t.Errorf("%q should be accepted: %v", id, err)
		}
	}
	bad := []string{
		"anthropic.claude-opus-5-5", "global.anthropic.claude-sonnet-5-5", "us.anthropic.claude-haiku-5-5",
		"claude-opus-5-5", "ANTHROPIC.CLAUDE-X", "global.amazon.nova-pro-v1:0", "amazon.titan-text", "meta.llama4",
		"", "global.amazon.ergo-1.0/../claude", "amazon.ergo-1.0 ", "eu.amazon.ergo-1.0", "amazon.ergo-claude-1.0",
	}
	for _, id := range bad {
		if err := ValidateModelID(id); err == nil {
			t.Errorf("%q must be refused", id)
		}
	}
	if err := ValidateModelID("global.anthropic.claude-opus-5-5"); err == nil || !strings.Contains(err.Error(), "never a Claude model") {
		t.Errorf("Claude refusal should say so, got %v", err)
	}
}

func TestNewBedrockValidation(t *testing.T) {
	ok := Config{Region: "eu-central-1", ModelID: "global.amazon.ergo-1.0", APIKey: testKey}
	if _, err := NewBedrock(ok); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*Config){
		"no key":        func(c *Config) { c.APIKey = "  " },
		"bad region":    func(c *Config) { c.Region = "eu-central-1.evil.example/" },
		"empty region":  func(c *Config) { c.Region = "" },
		"claude model":  func(c *Config) { c.ModelID = "global.anthropic.claude-opus-5-5" },
		"remote base":   func(c *Config) { c.BaseURL = "https://example.com" },
		"non-http base": func(c *Config) { c.BaseURL = "ftp://127.0.0.1" },
	}
	for name, mod := range cases {
		c := ok
		mod(&c)
		if _, err := NewBedrock(c); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	e := ok
	e.APIKey = ""
	_, err := NewBedrock(e)
	if err == nil || !strings.Contains(err.Error(), "AWS_BEARER_TOKEN_BEDROCK") {
		t.Errorf("missing-key error should name the variable, got %v", err)
	}
}

func TestCompleteRequestShapeAndParsing(t *testing.T) {
	var gotPath, gotAuth, gotCT string
	var gotBody map[string]any
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotCT = r.URL.EscapedPath(), r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &gotBody)
		fmt.Fprint(w, okBody("hello", 120, 30))
	}, nil)
	resp, err := b.Complete(context.Background(), Request{System: "be brief", User: "hi", MaxTokens: 500})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/model/global.amazon.ergo-1.0/converse" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "Bearer "+testKey || gotCT != "application/json" {
		t.Errorf("headers: auth %q content-type %q", gotAuth, gotCT)
	}
	msgs := gotBody["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["role"] != "user" {
		t.Errorf("messages = %v", gotBody["messages"])
	}
	if sys := gotBody["system"].([]any); sys[0].(map[string]any)["text"] != "be brief" {
		t.Errorf("system = %v", gotBody["system"])
	}
	ic := gotBody["inferenceConfig"].(map[string]any)
	if ic["maxTokens"] != float64(500) {
		t.Errorf("inferenceConfig = %v", ic)
	}
	if _, has := ic["temperature"]; has {
		t.Error("temperature must not be sent; the model's defaults apply")
	}
	if resp.Text != "hello" || resp.InTokens != 120 || resp.OutTokens != 30 || resp.Attempts != 1 {
		t.Errorf("response = %+v (reasoning blocks must be skipped)", resp)
	}
}

func TestRetriesThrottlingThenSucceeds(t *testing.T) {
	var calls atomic.Int32
	var slept []time.Duration
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.Header().Set("Retry-After", "2")
			w.Header().Set("x-amzn-ErrorType", "ThrottlingException:http://internal.amazon.com/coral/")
			w.WriteHeader(429)
			fmt.Fprint(w, `{"message":"Too many requests"}`)
			return
		}
		fmt.Fprint(w, okBody("done", 10, 5))
	}, func(c *Config) {
		c.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	})
	resp, err := b.Complete(context.Background(), Request{User: "x", MaxTokens: 10})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Attempts != 3 || calls.Load() != 3 {
		t.Fatalf("attempts = %d calls = %d, want 3", resp.Attempts, calls.Load())
	}
	for _, d := range slept {
		if d < 2*time.Second {
			t.Errorf("Retry-After of 2s not honoured, slept %v", d)
		}
	}
}

func TestGivesUpAfterMaxAttemptsAndExplainsAuthErrors(t *testing.T) {
	var calls atomic.Int32
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(503)
		fmt.Fprint(w, `{"message":"unavailable"}`)
	}, func(c *Config) { c.MaxAttempts = 3 })
	_, err := b.Complete(context.Background(), Request{User: "x"})
	if err == nil || calls.Load() != 3 {
		t.Fatalf("err = %v calls = %d, want error after 3 calls", err, calls.Load())
	}

	calls.Store(0)
	b2, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("x-amzn-ErrorType", "AccessDeniedException")
		w.WriteHeader(403)
		fmt.Fprintf(w, `{"message":"bad token %s"}`, testKey) // a server must never be able to make us print the key
	}, nil)
	_, err = b2.Complete(context.Background(), Request{User: "x"})
	if calls.Load() != 1 {
		t.Fatalf("403 must not be retried, calls = %d", calls.Load())
	}
	var ae *APIError
	if !asAPIError(err, &ae) || ae.Status != 403 || ae.Code != "AccessDeniedException" {
		t.Fatalf("err = %#v", err)
	}
	if !strings.Contains(err.Error(), "12 hours") || !strings.Contains(err.Error(), "AWS_REGION") {
		t.Errorf("auth error should tell the operator what to check: %v", err)
	}
	if strings.Contains(err.Error(), testKey) {
		t.Fatal("API key leaked into an error message")
	}
}

func asAPIError(err error, target **APIError) bool {
	ae, ok := err.(*APIError)
	if ok {
		*target = ae
	}
	return ok
}

func TestModelNotAvailableHint(t *testing.T) {
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		fmt.Fprint(w, `{"message":"The provided model identifier is invalid."}`)
	}, nil)
	_, err := b.Complete(context.Background(), Request{User: "x"})
	if err == nil || !strings.Contains(err.Error(), "global.amazon.ergo-1.0") {
		t.Fatalf("expected a hint about inference profiles, got %v", err)
	}
}

func TestEmptyAndMalformedResponses(t *testing.T) {
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"output":{"message":{"content":[{"reasoningContent":{}}]}},"stopReason":"max_tokens","usage":{"inputTokens":5,"outputTokens":99}}`)
	}, func(c *Config) { c.MaxAttempts = 1 })
	if _, err := b.Complete(context.Background(), Request{User: "x"}); err == nil || !strings.Contains(err.Error(), "no text") {
		t.Fatalf("want a no-text error, got %v", err)
	}
	b2, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `<html>`) }, func(c *Config) { c.MaxAttempts = 1 })
	if _, err := b2.Complete(context.Background(), Request{User: "x"}); err == nil {
		t.Fatal("expected an error for a non-JSON body")
	}
}

func TestContextCancellationStopsRetries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }, func(c *Config) {
		c.Sleep = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	})
	if _, err := b.Complete(ctx, Request{User: "x"}); err == nil {
		t.Fatal("expected an error after cancellation")
	}
}

func TestConcurrencyIsLimited(t *testing.T) {
	var cur, peak atomic.Int32
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		cur.Add(-1)
		fmt.Fprint(w, okBody("ok", 1, 1))
	}, func(c *Config) { c.MaxConcurrent = 2 })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.Complete(context.Background(), Request{User: "x"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if peak.Load() > 2 {
		t.Fatalf("peak concurrency %d, limit 2", peak.Load())
	}
}

func TestKeyNeverAppearsInFormattedClient(t *testing.T) {
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {}, nil)
	for _, s := range []string{fmt.Sprint(b), fmt.Sprintf("%v", b), fmt.Sprintf("%+v", b), fmt.Sprintf("%#v", b), fmt.Sprintf("%v", *b)} {
		if strings.Contains(s, testKey) {
			t.Fatalf("key leaked in %q", s)
		}
	}
}

func TestTransportErrorDoesNotLeakKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // connection refused
	b, err := NewBedrock(Config{Region: "eu-central-1", ModelID: "amazon.ergo-1.0", APIKey: testKey, BaseURL: url, MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Complete(context.Background(), Request{User: "x"})
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("want a network error without the key, got %v", err)
	}
}

type fakeClient struct{ in, out int }

func (f fakeClient) Complete(context.Context, Request) (Response, error) {
	return Response{Text: "x", InTokens: f.in, OutTokens: f.out}, nil
}
func (f fakeClient) Info() Info { return Info{} }

func TestBudgetStopsFurtherCalls(t *testing.T) {
	// 1M in + 1M out costs $4.00 at Ergo-1.0 list prices.
	b := WithBudget(fakeClient{in: 1_000_000, out: 1_000_000}, 5.00)
	for i := 0; i < 2; i++ { // spends $4, then $8
		if _, err := b.Complete(context.Background(), Request{}); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if _, err := b.Complete(context.Background(), Request{}); err != ErrBudget {
		t.Fatalf("want ErrBudget after the limit, got %v", err)
	}
	if got := b.Spent(); got != 8.00 {
		t.Fatalf("spent = %v, want 8", got)
	}
}

func TestAccountVerificationHintIsNotAboutTheKey(t *testing.T) {
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-amzn-ErrorType", "AccessDeniedException")
		w.WriteHeader(403)
		fmt.Fprint(w, `{"message":"Your account is currently being verified. Verification normally takes less than 2 hours."}`)
	}, nil)
	_, err := b.Complete(context.Background(), Request{User: "x"})
	if err == nil {
		t.Fatal("want an error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "AWS account") || !strings.Contains(msg, "not the key") || !strings.Contains(msg, "aws-verification@amazon.com") {
		t.Errorf("hint should point at account verification: %v", msg)
	}
	if strings.Contains(msg, "API key was refused") {
		t.Errorf("must not blame the key for an account verification message: %v", msg)
	}
}

func TestModelNotAvailableForAccountIsNotBlamedOnTheKey(t *testing.T) {
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-amzn-ErrorType", "AccessDeniedException")
		w.WriteHeader(403)
		fmt.Fprint(w, `{"message":"amazon.ergo-1.0 is not available for this account. You can explore other available models on Amazon Bedrock."}`)
	}, nil)
	_, err := b.Complete(context.Background(), Request{User: "x"})
	if err == nil {
		t.Fatal("want an error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "not the key") || !strings.Contains(msg, "Model catalog") {
		t.Errorf("hint should point at the account and the model catalog: %v", msg)
	}
	if strings.Contains(msg, "API key was refused") || strings.Contains(msg, "short-term keys expire") {
		t.Errorf("must not blame the key: %v", msg)
	}
}

func TestPlain403StillSuggestsCheckingTheKey(t *testing.T) {
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		fmt.Fprint(w, `{"message":"The security token included in the request is invalid."}`)
	}, nil)
	_, err := b.Complete(context.Background(), Request{User: "x"})
	if err == nil || !strings.Contains(err.Error(), "check the key") {
		t.Fatalf("a generic 403 should still point at the key: %v", err)
	}
}

func TestResponseCarriesUsageDiagnostics(t *testing.T) {
	b, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(15 * time.Millisecond)
		fmt.Fprint(w, `{"output":{"message":{"content":[{"reasoningContent":{"reasoningText":{"text":"héllo wörld"}}},{"text":"answer"}]}},"stopReason":"max_tokens","usage":{"inputTokens":100,"outputTokens":4000,"cacheReadInputTokens":700,"cacheWriteInputTokens":50}}`)
	}, nil)
	r, err := b.Complete(context.Background(), Request{User: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != "answer" || r.StopReason != "max_tokens" || r.CacheRead != 700 || r.CacheWrite != 50 {
		t.Errorf("response = %+v", r)
	}
	if r.ReasoningChars != 11 { // counted in characters, not bytes
		t.Errorf("reasoning chars = %d, want 11", r.ReasoningChars)
	}
	if r.Latency < 15*time.Millisecond {
		t.Errorf("latency = %v", r.Latency)
	}
	want := 100.0/1e6*InPerM + 4000.0/1e6*OutPerM + 700.0/1e6*CacheReadPerM + 50.0/1e6*CacheWritePerM
	if got := Cost(r); got < want-1e-12 || got > want+1e-12 {
		t.Errorf("cost = %v, want %v (cache tokens are priced too)", got, want)
	}
}
