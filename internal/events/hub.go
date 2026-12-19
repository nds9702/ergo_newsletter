// Package events is the telemetry bus between the Ergo actors and the user
// interfaces (browser dashboard and terminal UI).
//
// Actors publish through a Hub. Publishing never blocks: every subscriber has a
// buffered channel and a slow consumer simply drops events. That keeps actor
// callbacks non-blocking, which is a hard rule in Ergo.
package events

import (
	"fmt"
	"sync"
	"time"
)

// Pricing for Amazon Ergo-1.0 on Bedrock (Global CRIS, Standard tier), USD per
// million tokens. Source: the Amazon Bedrock model card for Amazon Ergo-1.0.
const (
	ErgoInPerM  = 1.00
	ErgoOutPerM = 3.00
)

// Cost converts token counts to USD at Ergo-1.0 list prices.
func Cost(in, out int) float64 {
	return float64(in)/1e6*ErgoInPerM + float64(out)/1e6*ErgoOutPerM
}

type Kind string

const (
	KindState  Kind = "state"
	KindPulse  Kind = "pulse"
	KindLog    Kind = "log"
	KindTokens Kind = "tokens"
	KindDigest Kind = "digest"
	KindRun    Kind = "run"
)

// Node states shown on the map.
const (
	StateIdle    = "idle"
	StateWorking = "working"
	StateCrashed = "crashed"
)

type DigestItem struct {
	Rank   int    `json:"rank"`
	Score  int    `json:"score"`
	Source string `json:"source"`
	Title  string `json:"title"`
	Why    string `json:"why"`
	Link   string `json:"link,omitempty"` // http or https only; empty for fictional news
}

// Totals are running counters since the node started.
type Totals struct {
	Runs       int     `json:"runs"`
	Digests    int     `json:"digests"`
	Restarts   int     `json:"restarts"`
	TokensIn   int     `json:"tokensIn"`
	TokensOut  int     `json:"tokensOut"`
	CostUSD    float64 `json:"costUSD"`
	MonoIn     int     `json:"monoIn"`
	MonoOut    int     `json:"monoOut"`
	MonoCost   float64 `json:"monoCostUSD"`
	LastRunSec float64 `json:"lastRunSec"`
}

type Event struct {
	Seq      uint64       `json:"seq"`
	At       time.Time    `json:"at"`
	Kind     Kind         `json:"kind"`
	Node     string       `json:"node,omitempty"`
	State    string       `json:"state,omitempty"`
	Restarts int          `json:"restarts,omitempty"`
	From     string       `json:"from,omitempty"`
	To       string       `json:"to,omitempty"`
	Label    string       `json:"label,omitempty"`
	Level    string       `json:"level,omitempty"`
	Text     string       `json:"text,omitempty"`
	Run      int          `json:"run,omitempty"`
	Degraded bool         `json:"degraded,omitempty"`
	In       int          `json:"in,omitempty"`
	Out      int          `json:"out,omitempty"`
	Items    []DigestItem `json:"items,omitempty"`
	Totals   *Totals      `json:"totals,omitempty"`
}

type NodeSpec struct {
	Name  string  `json:"name"`
	Label string  `json:"label"`
	Role  string  `json:"role"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
}

type Edge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Kind string `json:"kind"` // "data" or "supervise"
}

type Topology struct {
	Nodes []NodeSpec `json:"nodes"`
	Edges []Edge     `json:"edges"`
}

type NodeInfo struct {
	NodeSpec
	State    string `json:"state"`
	Restarts int    `json:"restarts"`
	started  bool
}

// ModeInfo says whether the Newsroom is calling a real model.
type ModeInfo struct {
	Live      bool    `json:"live"`
	Provider  string  `json:"provider,omitempty"`
	Model     string  `json:"model,omitempty"`
	Region    string  `json:"region,omitempty"`
	BudgetUSD float64 `json:"budgetUSD,omitempty"`
	News      string  `json:"news"` // "fictional" or "rss"
	Feeds     int     `json:"feeds,omitempty"`
}

// Snapshot is the full state a new client needs to catch up.
type Snapshot struct {
	Mode     ModeInfo   `json:"mode"`
	Topology Topology   `json:"topology"`
	Nodes    []NodeInfo `json:"nodes"`
	Totals   Totals     `json:"totals"`
	Logs     []Event    `json:"logs"`
	Digest   *Event     `json:"digest,omitempty"`
}

type Hub struct {
	mu     sync.Mutex
	seq    uint64
	run    int
	subs   map[chan Event]struct{}
	mode   ModeInfo
	topo   Topology
	nodes  map[string]*NodeInfo
	totals Totals
	logs   []Event
	digest *Event
	runAt  map[int]time.Time
}

func NewHub(topo Topology) *Hub {
	h := &Hub{
		subs:  map[chan Event]struct{}{},
		topo:  topo,
		nodes: map[string]*NodeInfo{},
		runAt: map[int]time.Time{},
	}
	for _, n := range topo.Nodes {
		h.nodes[n.Name] = &NodeInfo{NodeSpec: n, State: StateIdle}
	}
	return h
}

// Subscribe returns a buffered event channel and a cancel function.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 1024)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

// SetMode records whether the model behind the agents is real. Call it before
// the first client connects.
func (h *Hub) SetMode(m ModeInfo) {
	h.mu.Lock()
	h.mode = m
	h.mu.Unlock()
}

func (h *Hub) Snapshot() Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := Snapshot{Topology: h.topo, Totals: h.totals, Mode: h.mode}
	for _, spec := range h.topo.Nodes {
		s.Nodes = append(s.Nodes, *h.nodes[spec.Name])
	}
	s.Logs = append([]Event(nil), h.logs...)
	if h.digest != nil {
		d := *h.digest
		s.Digest = &d
	}
	return s
}

// publishLocked stamps and fans out an event. h.mu must be held.
func (h *Hub) publishLocked(e Event) {
	h.seq++
	e.Seq = h.seq
	e.At = time.Now()
	if e.Kind == KindLog {
		h.logs = append(h.logs, e)
		if len(h.logs) > 60 {
			h.logs = h.logs[len(h.logs)-60:]
		}
	}
	if e.Kind == KindDigest {
		d := e
		h.digest = &d
	}
	for ch := range h.subs {
		select {
		case ch <- e:
		default: // slow consumer: drop
		}
	}
}

func (h *Hub) totalsCopy() *Totals { t := h.totals; return &t }

// NextRun allocates a run number and remembers when it started.
func (h *Hub) NextRun(trigger string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.run++
	h.totals.Runs++
	h.runAt[h.run] = time.Now()
	h.publishLocked(Event{Kind: KindRun, Run: h.run, Label: trigger, Totals: h.totalsCopy()})
	return h.run
}

// NodeStarted is called from an actor's Init. The first call marks the node
// up; later calls are restarts by a supervisor.
func (h *Hub) NodeStarted(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n, ok := h.nodes[name]
	if !ok {
		return
	}
	restart := n.started
	n.started = true
	n.State = StateIdle
	if restart {
		n.Restarts++
		h.totals.Restarts++
	}
	h.publishLocked(Event{Kind: KindState, Node: name, State: StateIdle, Restarts: n.Restarts, Label: map[bool]string{true: "restarted", false: "started"}[restart], Totals: h.totalsCopy()})
	if restart {
		h.publishLocked(Event{Kind: KindLog, Level: "info", Node: name, Text: fmt.Sprintf("%s restarted by its supervisor (restart #%d)", name, n.Restarts)})
	}
}

func (h *Hub) NodeCrashed(name, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n, ok := h.nodes[name]
	if !ok {
		return
	}
	n.State = StateCrashed
	h.publishLocked(Event{Kind: KindState, Node: name, State: StateCrashed, Restarts: n.Restarts, Label: reason})
	h.publishLocked(Event{Kind: KindLog, Level: "error", Node: name, Text: fmt.Sprintf("%s terminated abnormally: %s", name, reason)})
}

func (h *Hub) SetState(name, state string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n, ok := h.nodes[name]
	if !ok || n.State == state {
		return
	}
	n.State = state
	h.publishLocked(Event{Kind: KindState, Node: name, State: state, Restarts: n.Restarts})
}

// Pulse records a message moving from one node to another.
func (h *Hub) Pulse(from, to, label string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.publishLocked(Event{Kind: KindPulse, From: from, To: to, Label: label})
}

func (h *Hub) Logf(level, node, format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.publishLocked(Event{Kind: KindLog, Level: level, Node: node, Text: fmt.Sprintf(format, args...)})
}

// Tokens books one model call (swarm side).
func (h *Hub) Tokens(node string, in, out int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.totals.TokensIn += in
	h.totals.TokensOut += out
	h.totals.CostUSD = Cost(h.totals.TokensIn, h.totals.TokensOut)
	h.publishLocked(Event{Kind: KindTokens, Node: node, In: in, Out: out, Totals: h.totalsCopy()})
}

// Digest books a finished run together with what one big prompt would have
// used. text is the full briefing in markdown.
func (h *Hub) Digest(run int, items []DigestItem, text string, degraded bool, monoIn, monoOut int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.totals.Digests++
	h.totals.MonoIn += monoIn
	h.totals.MonoOut += monoOut
	h.totals.MonoCost = Cost(h.totals.MonoIn, h.totals.MonoOut)
	if at, ok := h.runAt[run]; ok {
		h.totals.LastRunSec = time.Since(at).Seconds()
		delete(h.runAt, run)
	}
	h.publishLocked(Event{Kind: KindDigest, Run: run, Items: items, Text: text, Degraded: degraded, Totals: h.totalsCopy()})
}
