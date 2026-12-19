// Package llm is the only place the Newsroom talks to a language model.
//
// It supports exactly one model family: Amazon Ergo-1.0 on Amazon Bedrock.
// ValidateModelID refuses every other model id, and in particular anything
// that names a Claude or Anthropic model, so a mistaken flag or environment
// variable cannot send a prompt (or the API key) to a different model.
package llm

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Request is one single-turn model call.
type Request struct {
	System    string
	User      string
	MaxTokens int
}

// Response is what a call returned. Tokens are the usage Bedrock reports,
// which is what is billed.
type Response struct {
	Text       string
	InTokens   int
	OutTokens  int
	StopReason string
	Attempts   int

	// Diagnostics, so a surprising bill can be explained from the log.
	CacheRead      int           // input tokens served from a prompt cache
	CacheWrite     int           // input tokens written to a prompt cache
	ReasoningChars int           // characters of reasoning text the model returned
	Latency        time.Duration // wall time of the whole call, retries included
}

// Info describes the endpoint a client talks to. It never contains the key.
type Info struct {
	Provider string
	ModelID  string
	Region   string
}

// Client makes model calls. Implementations must be safe for concurrent use.
type Client interface {
	Complete(ctx context.Context, r Request) (Response, error)
	Info() Info
}

// APIError is a non-success answer from the service.
type APIError struct {
	Status  int
	Code    string // for example ThrottlingException
	Message string
	Hint    string // what the operator can do about it
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("bedrock returned HTTP %d", e.Status)
	if e.Code != "" {
		s += " " + e.Code
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.Hint != "" {
		s += " (" + e.Hint + ")"
	}
	return s
}

// ErrBudget is returned once the spending limit has been reached.
var ErrBudget = errors.New("spending limit reached; no further model calls will be made")

// The only model ids the Newsroom accepts: the base id and its cross-Region
// inference profiles, as listed in the Amazon Bedrock model card.
var ergoID = regexp.MustCompile(`^(global\.|us\.)?amazon\.ergo-[0-9]+(\.[0-9]+)*$`)

// ValidateModelID accepts Amazon Ergo model ids only.
func ValidateModelID(id string) error {
	low := strings.ToLower(id)
	if strings.Contains(low, "claude") || strings.Contains(low, "anthropic") {
		return fmt.Errorf("model %q is refused: this app calls Amazon Ergo-1.0 only, never a Claude model", id)
	}
	if !ergoID.MatchString(id) {
		return fmt.Errorf("model %q is refused: only Amazon Ergo model ids are allowed (for example global.amazon.ergo-1.0)", id)
	}
	return nil
}

// Prices for Amazon Ergo-1.0, Global cross-Region inference, Standard tier
// (Amazon Bedrock model card), USD per million tokens.
const (
	InPerM         = 1.00
	OutPerM        = 3.00
	CacheReadPerM  = 0.03
	CacheWritePerM = 1.25
)

// Cost is the list price of one call's billed usage, in USD.
func Cost(r Response) float64 {
	return float64(r.InTokens)/1e6*InPerM + float64(r.OutTokens)/1e6*OutPerM +
		float64(r.CacheRead)/1e6*CacheReadPerM + float64(r.CacheWrite)/1e6*CacheWritePerM
}

// Budget caps what one process may spend. Calls already in flight when the
// limit is crossed still finish, so the overshoot is at most the cost of the
// concurrent calls (a few thousand tokens each).
type Budget struct {
	inner Client
	max   float64
	mu    sync.Mutex
	spent float64
}

// WithBudget wraps a client with a spending limit in USD.
func WithBudget(c Client, maxUSD float64) *Budget { return &Budget{inner: c, max: maxUSD} }

func (b *Budget) Info() Info { return b.inner.Info() }

// Spent is the cost booked so far.
func (b *Budget) Spent() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spent
}

func (b *Budget) Complete(ctx context.Context, r Request) (Response, error) {
	b.mu.Lock()
	over := b.spent >= b.max
	b.mu.Unlock()
	if over {
		return Response{}, ErrBudget
	}
	resp, err := b.inner.Complete(ctx, r)
	b.mu.Lock()
	b.spent += Cost(resp)
	b.mu.Unlock()
	return resp, err
}
