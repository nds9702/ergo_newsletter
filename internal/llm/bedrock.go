package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var regionRe = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)

// Config configures a Bedrock client. APIKey is the Amazon Bedrock API key
// (the value of AWS_BEARER_TOKEN_BEDROCK); it is sent only as a bearer token to
// the bedrock-runtime endpoint of Region.
type Config struct {
	Region  string
	ModelID string
	APIKey  string

	MaxAttempts   int           // per call, including the first; default 4
	Timeout       time.Duration // per attempt; default 90s
	MaxConcurrent int           // simultaneous calls; default 3

	// Test hooks. BaseURL must point at a loopback address; it replaces the
	// AWS endpoint so tests can run against a local fake.
	BaseURL string
	HTTP    *http.Client
	Sleep   func(ctx context.Context, d time.Duration) error
}

// Bedrock calls the Converse API of Amazon Bedrock with a bearer API key.
type Bedrock struct {
	cfg  Config
	base string
	sem  chan struct{}
}

// NewBedrock validates the configuration. It does not contact the network.
func NewBedrock(c Config) (*Bedrock, error) {
	if strings.TrimSpace(c.APIKey) == "" {
		return nil, errors.New("no Bedrock API key: set AWS_BEARER_TOKEN_BEDROCK in your shell (never in a file in this repository)")
	}
	if !regionRe.MatchString(c.Region) {
		return nil, fmt.Errorf("invalid AWS Region %q: set AWS_REGION or --region, for example eu-central-1", c.Region)
	}
	if err := ValidateModelID(c.ModelID); err != nil {
		return nil, err
	}
	b := &Bedrock{cfg: c}
	if c.BaseURL != "" {
		u, err := url.Parse(c.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, errors.New("BaseURL must be an http(s) URL")
		}
		host := u.Hostname()
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, errors.New("BaseURL is for tests and must be a loopback address; the key is never sent elsewhere")
		}
		b.base = strings.TrimRight(c.BaseURL, "/")
	} else {
		b.base = "https://bedrock-runtime." + c.Region + ".amazonaws.com"
	}
	if b.cfg.MaxAttempts <= 0 {
		b.cfg.MaxAttempts = 4
	}
	if b.cfg.Timeout <= 0 {
		b.cfg.Timeout = 90 * time.Second
	}
	if b.cfg.MaxConcurrent <= 0 {
		b.cfg.MaxConcurrent = 3
	}
	if b.cfg.HTTP == nil {
		b.cfg.HTTP = &http.Client{}
	}
	if b.cfg.Sleep == nil {
		b.cfg.Sleep = sleepCtx
	}
	b.sem = make(chan struct{}, b.cfg.MaxConcurrent)
	return b, nil
}

func (b *Bedrock) Info() Info {
	return Info{Provider: "Amazon Bedrock", ModelID: b.cfg.ModelID, Region: b.cfg.Region}
}

// String, GoString and Format keep the key out of logs and error dumps.
func (b Bedrock) String() string             { return "bedrock(" + b.cfg.ModelID + "@" + b.cfg.Region + ")" }
func (b Bedrock) GoString() string           { return b.String() }
func (b Bedrock) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, b.String()) }

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type textBlock struct {
	Text string `json:"text"`
}

type converseRequest struct {
	System          []textBlock `json:"system,omitempty"`
	Messages        []message   `json:"messages"`
	InferenceConfig struct {
		MaxTokens int `json:"maxTokens,omitempty"`
	} `json:"inferenceConfig"`
}

type message struct {
	Role    string      `json:"role"`
	Content []textBlock `json:"content"`
}

type converseResponse struct {
	Output struct {
		Message struct {
			Content []struct {
				Text             *string `json:"text"`
				ReasoningContent *struct {
					ReasoningText struct {
						Text string `json:"text"`
					} `json:"reasoningText"`
				} `json:"reasoningContent"`
			} `json:"content"`
		} `json:"message"`
	} `json:"output"`
	StopReason string `json:"stopReason"`
	Usage      struct {
		InputTokens           int `json:"inputTokens"`
		OutputTokens          int `json:"outputTokens"`
		CacheReadInputTokens  int `json:"cacheReadInputTokens"`
		CacheWriteInputTokens int `json:"cacheWriteInputTokens"`
	} `json:"usage"`
}

// Complete sends one Converse request, retrying throttling and transient
// server errors with backoff. Only temperature-free defaults are sent: the
// model's own sampling settings apply.
func (b *Bedrock) Complete(ctx context.Context, r Request) (Response, error) {
	select {
	case b.sem <- struct{}{}:
		defer func() { <-b.sem }()
	case <-ctx.Done():
		return Response{}, ctx.Err()
	}

	var body converseRequest
	if r.System != "" {
		body.System = []textBlock{{Text: r.System}}
	}
	body.Messages = []message{{Role: "user", Content: []textBlock{{Text: r.User}}}}
	body.InferenceConfig.MaxTokens = r.MaxTokens
	payload, err := json.Marshal(body)
	if err != nil {
		return Response{}, err
	}
	endpoint := b.base + "/model/" + url.PathEscape(b.cfg.ModelID) + "/converse"

	start := time.Now()
	var last error
	for attempt := 1; attempt <= b.cfg.MaxAttempts; attempt++ {
		resp, wait, err := b.once(ctx, endpoint, payload)
		if err == nil {
			resp.Attempts = attempt
			resp.Latency = time.Since(start)
			return resp, nil
		}
		last = err
		if !retryable(err) || attempt == b.cfg.MaxAttempts || ctx.Err() != nil {
			break
		}
		if wait <= 0 {
			wait = time.Duration(1<<(attempt-1)) * time.Second
		}
		wait += time.Duration(rand.Int64N(int64(300 * time.Millisecond)))
		if err := b.cfg.Sleep(ctx, wait); err != nil {
			return Response{}, err
		}
	}
	return Response{}, last
}

func (b *Bedrock) once(ctx context.Context, endpoint string, payload []byte) (Response, time.Duration, error) {
	cctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return Response{}, 0, b.scrub(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+b.cfg.APIKey)

	res, err := b.cfg.HTTP.Do(req)
	if err != nil {
		return Response{}, 0, &transportError{err: b.scrub(err)}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return Response{}, 0, &transportError{err: b.scrub(err)}
	}
	if res.StatusCode != http.StatusOK {
		var wait time.Duration
		if s, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && s > 0 && s <= 30 {
			wait = time.Duration(s) * time.Second
		}
		return Response{}, wait, b.apiError(res, data)
	}
	var out converseResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return Response{}, 0, fmt.Errorf("bedrock returned a body that is not Converse JSON: %w", err)
	}
	var text strings.Builder
	reasoning := 0
	for _, c := range out.Output.Message.Content {
		if c.Text != nil { // the briefing is the text blocks only
			text.WriteString(*c.Text)
		}
		if c.ReasoningContent != nil {
			reasoning += len([]rune(c.ReasoningContent.ReasoningText.Text))
		}
	}
	if text.Len() == 0 {
		return Response{}, 0, fmt.Errorf("bedrock returned no text (stopReason %q, %d output tokens)", out.StopReason, out.Usage.OutputTokens)
	}
	return Response{
		Text: text.String(), InTokens: out.Usage.InputTokens, OutTokens: out.Usage.OutputTokens, StopReason: out.StopReason,
		CacheRead: out.Usage.CacheReadInputTokens, CacheWrite: out.Usage.CacheWriteInputTokens, ReasoningChars: reasoning,
	}, 0, nil
}

type transportError struct{ err error }

func (e *transportError) Error() string { return "network error calling bedrock: " + e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

func retryable(err error) bool {
	var te *transportError
	if errors.As(err, &te) {
		return true
	}
	var ae *APIError
	if errors.As(err, &ae) {
		switch ae.Status {
		case 408, 424, 429, 500, 502, 503, 504:
			return true
		}
	}
	return false
}

func (b *Bedrock) apiError(res *http.Response, data []byte) error {
	e := &APIError{Status: res.StatusCode}
	var body struct {
		Message string `json:"message"`
		Type    string `json:"__type"`
	}
	_ = json.Unmarshal(data, &body)
	e.Code = res.Header.Get("x-amzn-ErrorType")
	if e.Code == "" {
		e.Code = body.Type
	}
	// Error types arrive as "ThrottlingException:http://..." or "com.amazon...#Name".
	if j := strings.LastIndex(e.Code, "#"); j >= 0 {
		e.Code = e.Code[j+1:]
	}
	if i := strings.Index(e.Code, ":"); i >= 0 {
		e.Code = e.Code[:i]
	}
	msg := body.Message
	if msg == "" && len(data) > 0 && len(data) < 300 {
		msg = string(data)
	}
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	e.Message = b.redact(strings.TrimSpace(msg))

	low := strings.ToLower(msg)
	switch {
	case (res.StatusCode == 401 || res.StatusCode == 403) && (strings.Contains(low, "being verified") || strings.Contains(low, "account verification")):
		e.Hint = "this is about your AWS account, not the key: the account is still being verified. AWS says verification normally takes under 2 hours; if it lasts longer, write to aws-verification@amazon.com. Try again later"
	case (res.StatusCode == 401 || res.StatusCode == 403) && (strings.Contains(low, "not available for this account") || strings.Contains(low, "not authorized to access this model") || strings.Contains(low, "access to this model")):
		e.Hint = "AWS read your key and still refused: this account is not allowed to use this model, which is about the account, not the key. Check the model in the Amazon Bedrock console (Model catalog, same Region), the account's verification status and any use-case or subscription step it asks for; otherwise ask AWS Support. Changing the key will not help; a different Region may behave differently"
	case res.StatusCode == 401 || res.StatusCode == 403:
		e.Hint = "AWS refused the request. If the message above does not say otherwise, check the key: short-term keys expire after 12 hours and only work in the Region they were created in; long-term keys need bedrock:InvokeModel permission. Check AWS_BEARER_TOKEN_BEDROCK and AWS_REGION"
	case res.StatusCode == 404 || (res.StatusCode == 400 && strings.Contains(strings.ToLower(msg), "model")):
		e.Hint = "this model id is not available from this Region. Ergo-1.0 is served only through cross-Region profiles: global.amazon.ergo-1.0 works from eu-central-1, eu-central-2 and most other Regions, us.amazon.ergo-1.0 only from us-east-1, us-east-2, us-west-1 and us-west-2"
	case res.StatusCode == 429:
		e.Hint = "throttled; the client retries with backoff"
	}
	return e
}

func (b *Bedrock) redact(s string) string {
	if b.cfg.APIKey != "" {
		s = strings.ReplaceAll(s, b.cfg.APIKey, "[redacted]")
	}
	return s
}

// scrub removes the key from transport errors and drops the URL wrapper.
func (b *Bedrock) scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return errors.New(b.redact(err.Error()))
}
