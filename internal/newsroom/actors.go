package newsroom

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"

	"github.com/nds9702/ergo_newsletter/internal/events"
	"github.com/nds9702/ergo_newsletter/internal/feeds"
	"github.com/nds9702/ergo_newsletter/internal/llm"
	"github.com/nds9702/ergo_newsletter/internal/mock"
	"github.com/nds9702/ergo_newsletter/internal/prompts"
)

// Env is passed to every actor as its first Init argument. The Hub is a
// thread-safe, non-blocking telemetry sink, the one deliberate piece of shared
// state; the actors never share anything else.
type Env struct {
	Hub      *events.Hub
	Speed    float64 // time scale for simulated latency; 1 = realistic
	OutDir   string  // where finished briefings are written; empty = do not write
	Deadline time.Duration

	// Model is the real language model. Nil means mock mode: no calls are made.
	Model       llm.Client
	CallTimeout time.Duration // upper bound for one live call including retries

	// Feeds, when set, makes the scouts read real RSS and Atom feeds instead of
	// inventing fictional headlines. It is independent of Model.
	Feeds       *feeds.Fetcher
	FeedTimeout time.Duration // upper bound for one source's downloads
}

func (e *Env) feedTimeout() time.Duration {
	if e.FeedTimeout > 0 {
		return e.FeedTimeout
	}
	return 45 * time.Second
}

func (e *Env) callTimeout() time.Duration {
	if e.CallTimeout > 0 {
		return e.CallTimeout
	}
	return 3 * time.Minute
}

// D scales a simulated latency by the speed factor.
func (e *Env) D(d time.Duration) time.Duration {
	if e.Speed <= 0 {
		return d
	}
	return time.Duration(float64(d) / e.Speed)
}

// base gives every Newsroom actor the same startup, crash reporting and a
// per-actor random source.
type base struct {
	act.Actor
	env  *Env
	name string
	rnd  *rand.Rand
}

func (b *base) Init(args ...any) error {
	b.env = args[0].(*Env)
	b.name = args[1].(string)
	b.rnd = rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(len(b.name))))
	b.env.Hub.NodeStarted(b.name)
	return nil
}

func (b *base) Terminate(reason error) {
	if reason == nil || errors.Is(reason, gen.TerminateReasonNormal) || errors.Is(reason, gen.TerminateReasonShutdown) {
		return
	}
	b.env.Hub.NodeCrashed(b.name, reason.Error())
}

// crash is the chaos hook shared by every actor.
func (b *base) crash(m MessageCrash) error {
	if m.Reason == "" {
		m.Reason = "induced fault"
	}
	return errors.New(m.Reason)
}

func (b *base) hub() *events.Hub { return b.env.Hub }

// after schedules a message to ourselves; it stands in for "the call finished".
func (b *base) after(d time.Duration, msg any) {
	if _, err := b.SendAfter(b.PID(), msg, b.env.D(d)); err != nil {
		b.hub().Logf("error", b.name, "SendAfter failed: %v", err)
	}
}

// ---------------------------------------------------------------- coordinator

type coordinator struct{ base }

func createCoordinator() gen.ProcessBehavior { return &coordinator{} }

func (c *coordinator) HandleMessage(from gen.PID, message any) error {
	switch m := message.(type) {
	case MessageCrash:
		return c.crash(m)
	case gen.MessageCron:
		c.start("cron")
	case MessageRun:
		c.start(m.Trigger)
	case messageIdle:
		c.hub().SetState(c.name, events.StateIdle)
	}
	return nil
}

func (c *coordinator) start(trigger string) {
	h := c.hub()
	run := h.NextRun(trigger)
	h.Pulse(NodeCron, c.name, trigger)
	h.SetState(c.name, events.StateWorking)
	h.Logf("info", c.name, "run %d started by %s: %d sources", run, trigger, len(mock.Sources))

	items := 0
	for _, s := range mock.Sources {
		items += s.Items
	}
	if err := c.Send(gen.Atom(NodeEditor), MessageExpect{Run: run, Batches: len(mock.Sources), Items: items}); err == nil {
		h.Pulse(c.name, NodeEditor, "expect")
	}
	for _, s := range mock.Sources {
		if err := c.Send(gen.Atom(s.Name), MessageFetch{Run: run}); err != nil {
			h.Logf("warning", c.name, "cannot reach %s: %v", s.Name, err)
			continue
		}
		h.Pulse(c.name, s.Name, "fetch")
	}
	c.after(700*time.Millisecond, messageIdle{})
}

// ---------------------------------------------------------------------- scout

type scout struct {
	base
	inflight int
}

func createScout() gen.ProcessBehavior { return &scout{} }

func (s *scout) HandleMessage(from gen.PID, message any) error {
	switch m := message.(type) {
	case MessageCrash:
		return s.crash(m)
	case MessageFetch:
		s.inflight++
		s.hub().SetState(s.name, events.StateWorking)
		if s.env.Feeds != nil {
			s.fetchFeeds(m.Run)
			return nil
		}
		n := 16
		for _, src := range mock.Sources {
			if src.Name == s.name {
				n = src.Items
			}
		}
		items := mock.Generate(s.name, m.Run, n)
		latency := time.Duration(300+s.rnd.IntN(700)) * time.Millisecond // network fetch
		s.after(latency, messageFetched{Run: m.Run, Items: items})
	case messageFetched:
		s.inflight--
		s.hub().Pulse(NodeWeb, s.name, fmt.Sprintf("%d items", len(m.Items)))
		s.deliver(m.Run, m.Items)
	case messageFeed:
		s.inflight--
		s.feedDone(m)
	}
	return nil
}

// fetchFeeds starts the download of this scout's feeds in a meta process.
func (s *scout) fetchFeeds(run int) {
	src := strings.TrimPrefix(s.name, "scout-")
	if _, err := s.SpawnMeta(&feedCall{fetcher: s.env.Feeds, source: src, run: run, timeout: s.env.feedTimeout()}, gen.MetaOptions{}); err != nil {
		s.inflight--
		s.hub().Logf("error", s.name, "cannot start the feed download: %v", err)
		s.loseBatch(run)
		return
	}
	s.hub().Pulse(s.name, NodeWeb, "GET")
}

// feedDone turns downloaded items into a batch for an analyst. A source whose
// feeds all failed loses its batch: the editor is told at once and publishes a
// degraded briefing without waiting for its deadline.
func (s *scout) feedDone(m messageFeed) {
	h := s.hub()
	for _, w := range m.Warnings {
		h.Logf("warning", s.name, "feed skipped: %s", w)
	}
	if m.Err != nil {
		h.Logf("error", s.name, "no news from this source: %v", m.Err)
		h.Pulse(s.name, NodeWeb, "error")
		s.loseBatch(m.Run)
		return
	}
	src := strings.TrimPrefix(s.name, "scout-")
	heads := make([]mock.Headline, len(m.Items))
	for i, it := range m.Items {
		heads[i] = mock.Headline{ID: fmt.Sprintf("%s-%02d-r%d", src, i+1, m.Run), Source: src, Title: it.Title, Snippet: it.Snippet, Link: it.Link}
	}
	h.Pulse(NodeWeb, s.name, fmt.Sprintf("%d items", len(heads)))
	s.deliver(m.Run, heads)
}

// loseBatch tells the editor this source will not report.
func (s *scout) loseBatch(run int) {
	if err := s.Send(gen.Atom(NodeEditor), MessageBatchFailed{Run: run, Source: s.name}); err != nil {
		s.hub().Logf("warning", s.name, "cannot reach editor: %v", err)
	}
	if s.inflight <= 0 {
		s.hub().SetState(s.name, events.StateIdle)
	}
}

// deliver hands a batch to this source's analyst.
func (s *scout) deliver(run int, items []mock.Headline) {
	analyst := Analysts[sourceIndex(s.name)%len(Analysts)]
	if err := s.Send(gen.Atom(analyst), MessageBatch{Run: run, Source: s.name, Items: items}); err != nil {
		s.hub().Logf("warning", s.name, "cannot reach %s: %v", analyst, err)
	} else {
		s.hub().Pulse(s.name, analyst, fmt.Sprintf("%d items", len(items)))
	}
	if s.inflight <= 0 {
		s.hub().SetState(s.name, events.StateIdle)
	}
}

func sourceIndex(name string) int {
	for i, s := range mock.Sources {
		if s.Name == name {
			return i
		}
	}
	return 0
}

// -------------------------------------------------------------------- analyst

type analyst struct {
	base
	throttle int
	inflight int
}

func createAnalyst() gen.ProcessBehavior { return &analyst{} }

var errThrottled = errors.New("ThrottlingException: 429 too many requests (Amazon Ergo-1.0)")

func (a *analyst) HandleMessage(from gen.PID, message any) error {
	h := a.hub()
	switch m := message.(type) {
	case MessageCrash:
		return a.crash(m)
	case MessageThrottle:
		a.throttle += m.Calls
		h.Logf("warning", a.name, "model endpoint will throttle the next %d call(s)", a.throttle)
	case MessageBatch:
		if a.throttle > 0 {
			a.throttle--
			h.Pulse(a.name, NodeBedrock, "429")
			return errThrottled
		}
		if a.env.Model != nil {
			a.liveBatch(m)
			return nil
		}
		a.inflight++
		h.SetState(a.name, events.StateWorking)
		prompt := prompts.ItemsBlock(mock.ToPromptItems(m.Items))
		in := mock.EstimateTokens(prompts.SystemAnalyst) + mock.EstimateTokens(prompt)
		scored := mock.Score(m.Items)
		out := mock.EstimateTokens(mock.AnalystOutput(scored))
		// Ergo-1.0 on Bedrock streams at about 400 output tokens per second.
		latency := 250*time.Millisecond + time.Duration(float64(out)/400*float64(time.Second))
		h.Pulse(a.name, NodeBedrock, fmt.Sprintf("%d tok in", in))
		a.after(latency, messageModelDone{Run: m.Run, Source: m.Source, Scored: scored, Seen: m.Items, In: in, Out: out})
	case messageLive:
		a.liveDone(m)
	case messageModelDone:
		a.inflight--
		h.Pulse(NodeBedrock, a.name, fmt.Sprintf("%d tok out", m.Out))
		h.Tokens(a.name, m.In, m.Out)
		if err := a.Send(gen.Atom(NodeEditor), MessageScored{Run: m.Run, Source: m.Source, Scored: m.Scored, Seen: m.Seen}); err != nil {
			h.Logf("warning", a.name, "cannot reach editor: %v", err)
		} else {
			h.Pulse(a.name, NodeEditor, "scores")
		}
		if a.inflight <= 0 {
			h.SetState(a.name, events.StateIdle)
		}
	}
	return nil
}

// liveBatch sends one source's items to the model. The call runs in a meta
// process; the result comes back as a messageLive.
func (a *analyst) liveBatch(m MessageBatch) {
	h := a.hub()
	req := llm.Request{System: prompts.SystemAnalyst, User: prompts.ItemsBlock(mock.ToPromptItems(m.Items)), MaxTokens: 4000}
	if err := a.callModel(req, messageLive{Kind: "analyst", Run: m.Run, Source: m.Source, Items: m.Items}); err != nil {
		h.Logf("error", a.name, "cannot start model call for %s: %v", m.Source, err)
		a.lose(m.Run, m.Source, m.Items)
		return
	}
	a.inflight++
	h.SetState(a.name, events.StateWorking)
	h.Pulse(a.name, NodeBedrock, fmt.Sprintf("%s: %d items", m.Source[len("scout-"):], len(m.Items)))
}

// lose tells the editor a batch is gone, so it can stop waiting for it.
func (a *analyst) lose(run int, source string, seen []mock.Headline) {
	if err := a.Send(gen.Atom(NodeEditor), MessageBatchFailed{Run: run, Source: source, Seen: seen}); err != nil {
		a.hub().Logf("warning", a.name, "cannot reach editor: %v", err)
	}
}

// liveDone handles a finished model call. A failed call is logged and its
// batch is reported lost, so the editor publishes a degraded briefing without
// waiting for its deadline. The
// analyst keeps running: crashing would not make the next call succeed, and a
// restart loop against a paid API is the wrong failure mode.
func (a *analyst) liveDone(m messageLive) {
	h := a.hub()
	a.inflight--
	defer func() {
		if a.inflight <= 0 {
			h.SetState(a.name, events.StateIdle)
		}
	}()
	if m.Err != nil {
		h.Pulse(NodeBedrock, a.name, "error")
		h.Logf("error", a.name, "model call for %s failed: %v", m.Source, m.Err)
		a.lose(m.Run, m.Source, m.Items)
		return
	}
	h.Pulse(NodeBedrock, a.name, fmt.Sprintf("%d tok out", m.Resp.OutTokens))
	h.Tokens(a.name, m.Resp.InTokens, m.Resp.OutTokens) // billed even if the reply is unusable
	logUsage(h, a.name, m.Source, m.Resp)
	scored, dropped := parseScores(m.Resp.Text, m.Items)
	if len(scored) == 0 {
		h.Logf("error", a.name, "model reply for %s held no usable scores (stop reason %q); batch lost", m.Source, m.Resp.StopReason)
		a.lose(m.Run, m.Source, m.Items)
		return
	}
	if dropped > 0 {
		h.Logf("warning", a.name, "%d of %d items from %s had no usable score and were left out", dropped, len(m.Items), m.Source)
	}
	if err := a.Send(gen.Atom(NodeEditor), MessageScored{Run: m.Run, Source: m.Source, Scored: scored, Seen: m.Items}); err != nil {
		h.Logf("warning", a.name, "cannot reach editor: %v", err)
		return
	}
	h.Pulse(a.name, NodeEditor, "scores")
}

// --------------------------------------------------------------------- editor

type runState struct {
	expected int
	got      int // batches accounted for, whether scored or lost
	lost     int
	scored   []mock.Scored
	seen     []mock.Headline // every item that reached an analyst, for the one-big-prompt estimate
	done     bool
	cancel   gen.CancelFunc
}

type editor struct {
	base
	runs map[int]*runState
}

func createEditor() gen.ProcessBehavior { return &editor{runs: map[int]*runState{}} }

func (e *editor) HandleMessage(from gen.PID, message any) error {
	h := e.hub()
	switch m := message.(type) {
	case MessageCrash:
		return e.crash(m)
	case MessageExpect:
		rs := &runState{expected: m.Batches}
		e.runs[m.Run] = rs
		deadline := e.env.Deadline
		if deadline <= 0 {
			deadline = 14 * time.Second
		}
		if cancel, err := e.SendAfter(e.PID(), messageDeadline{Run: m.Run}, e.env.D(deadline)); err == nil {
			rs.cancel = cancel
		}
	case MessageScored:
		rs, ok := e.runs[m.Run]
		if !ok || rs.done {
			h.Logf("warning", e.name, "late or orphan batch from %s for run %d ignored", m.Source, m.Run)
			return nil
		}
		rs.got++
		rs.scored = append(rs.scored, m.Scored...)
		rs.seen = append(rs.seen, m.Seen...)
		h.SetState(e.name, events.StateWorking)
		if rs.got >= rs.expected {
			e.finish(m.Run, rs, rs.lost > 0)
		}
	case MessageBatchFailed:
		rs, ok := e.runs[m.Run]
		if !ok || rs.done {
			return nil
		}
		rs.got++
		rs.lost++
		rs.seen = append(rs.seen, m.Seen...)
		h.Logf("warning", e.name, "batch from %s will not arrive (%d of %d accounted for)", m.Source, rs.got, rs.expected)
		if rs.got >= rs.expected {
			e.finish(m.Run, rs, true)
		}
	case messageDeadline:
		if rs, ok := e.runs[m.Run]; ok && !rs.done {
			h.Logf("warning", e.name, "run %d deadline: %d of %d batches arrived, writing a degraded briefing", m.Run, rs.got, rs.expected)
			e.finish(m.Run, rs, true)
		}
	case messageEditorDone:
		h.Pulse(NodeBedrock, e.name, fmt.Sprintf("%d tok out", m.Out))
		h.Tokens(e.name, m.In, m.Out)
		e.publish(m.Run, m.Top, mock.DigestMarkdown(m.Run, m.Top, m.Degraded), m.Degraded)
	case messageLive:
		e.liveDone(m)
	}
	return nil
}

// publish writes the briefing out and tells the dashboards.
func (e *editor) publish(run int, top []mock.Scored, md string, degraded bool) {
	h := e.hub()
	if e.env.OutDir != "" {
		if err := os.MkdirAll(e.env.OutDir, 0o755); err == nil {
			path := filepath.Join(e.env.OutDir, fmt.Sprintf("briefing-run-%d.md", run))
			if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
				h.Logf("warning", e.name, "could not write %s: %v", path, err)
			}
		}
	}
	var all []mock.Headline
	if rs, ok := e.runs[run]; ok {
		all = rs.seen
	}
	monoIn, monoOut := mock.MonolithTokens(all, run)
	h.Pulse(e.name, NodeDigest, fmt.Sprintf("run %d", run))
	h.Digest(run, mock.ToDigestItems(top), md, degraded, monoIn, monoOut)
	h.Logf("info", e.name, "briefing for run %d published (%d items%s)", run, len(top), map[bool]string{true: ", degraded", false: ""}[degraded])
	delete(e.runs, run)
	h.SetState(e.name, events.StateIdle)
}

func (e *editor) finish(run int, rs *runState, degraded bool) {
	h := e.hub()
	rs.done = true
	if rs.cancel != nil {
		rs.cancel()
	}
	scored := dedupeScored(rs.scored)
	top := mock.TopN(scored, 10)
	candidates := mock.TopN(scored, 20)
	h.SetState(e.name, events.StateWorking)

	if e.env.Model != nil {
		if len(top) == 0 {
			e.publish(run, top, mock.DigestMarkdown(run, top, true), true)
			return
		}
		req := llm.Request{System: prompts.SystemEditor, User: prompts.ScoredBlock(mock.ToScoredPromptItems(candidates)), MaxTokens: 4000}
		if err := e.callModel(req, messageLive{Kind: "editor", Run: run, Top: top, Degraded: degraded}); err != nil {
			h.Logf("error", e.name, "cannot start editor call: %v", err)
			e.publish(run, top, mock.DigestMarkdown(run, top, true), true)
			return
		}
		h.Pulse(e.name, NodeBedrock, fmt.Sprintf("%d items", len(candidates)))
		return
	}

	in := mock.EstimateTokens(prompts.SystemEditor) + mock.EstimateTokens(prompts.ScoredBlock(mock.ToScoredPromptItems(candidates)))
	out := mock.EstimateTokens(mock.DigestMarkdown(run, top, degraded))
	latency := 250*time.Millisecond + time.Duration(float64(out)/400*float64(time.Second))
	h.Pulse(e.name, NodeBedrock, fmt.Sprintf("%d tok in", in))
	e.after(latency, messageEditorDone{Run: run, Top: top, Degraded: degraded, In: in, Out: out})
}

// liveDone turns the editor's model reply into the published briefing. If the
// call failed, the briefing is rendered from the analysts' scores alone and
// marked degraded, so a model outage never leaves a run without output.
func (e *editor) liveDone(m messageLive) {
	h := e.hub()
	if m.Err != nil {
		h.Pulse(NodeBedrock, e.name, "error")
		h.Logf("error", e.name, "editor model call failed: %v; briefing rendered from scores only", m.Err)
		e.publish(m.Run, m.Top, mock.DigestMarkdown(m.Run, m.Top, true), true)
		return
	}
	h.Pulse(NodeBedrock, e.name, fmt.Sprintf("%d tok out", m.Resp.OutTokens))
	h.Tokens(e.name, m.Resp.InTokens, m.Resp.OutTokens)
	logUsage(h, e.name, "editor", m.Resp)
	if m.Resp.StopReason == "max_tokens" {
		h.Logf("warning", e.name, "the briefing hit the output token limit and may be cut off")
	}
	e.publish(m.Run, m.Top, m.Resp.Text, m.Degraded)
}

// ----------------------------------------------------------------- chaos, alerts

type chaos struct{ base }

func createChaos() gen.ProcessBehavior { return &chaos{} }

func (c *chaos) HandleMessage(from gen.PID, message any) error {
	switch m := message.(type) {
	case MessageCrash:
		return c.crash(m)
	case MessageChaos:
		victims := []string{NodeCoordinator, NodeEditor, NodeAlerts, Analysts[0], Analysts[1]}
		for _, s := range mock.Sources {
			victims = append(victims, s.Name)
		}
		v := victims[c.rnd.IntN(len(victims))]
		c.hub().SetState(c.name, events.StateWorking)
		c.hub().Logf("warning", c.name, "chaos: crashing %s", v)
		if err := c.Send(gen.Atom(v), MessageCrash{Reason: "chaos: induced fault"}); err == nil {
			c.hub().Pulse(c.name, v, "crash")
		}
		c.after(500*time.Millisecond, messageIdle{})
	case messageIdle:
		c.hub().SetState(c.name, events.StateIdle)
	}
	return nil
}

type alerts struct{ base }

func createAlerts() gen.ProcessBehavior { return &alerts{} }

func (a *alerts) HandleMessage(from gen.PID, message any) error {
	switch m := message.(type) {
	case MessageCrash:
		return a.crash(m)
	case gen.MessageCronFallback:
		a.hub().Pulse(NodeCron, a.name, "job failed")
		a.hub().Logf("error", a.name, "cron job %s failed (tag %q): %v", m.Job, m.Tag, m.Err)
	}
	return nil
}

// logUsage records what one live call cost and why, so a surprising bill can be
// explained afterwards: tokens as billed, cache tokens, whether the model
// returned reasoning text, the stop reason, attempts and latency.
func logUsage(h *events.Hub, who, what string, r llm.Response) {
	h.Logf("info", who, "usage: %s %d in, %d out (cache read %d, write %d), reasoning %d chars, stop %q, %d attempt(s), %.1fs",
		what, r.InTokens, r.OutTokens, r.CacheRead, r.CacheWrite, r.ReasoningChars, r.StopReason, r.Attempts, r.Latency.Seconds())
}

// dedupeScored drops items that two sources both carry (the same link, or the
// same title ignoring case and punctuation), keeping the higher score. Feeds of
// one publisher often overlap, and a briefing should not list a story twice.
func dedupeScored(in []mock.Scored) []mock.Scored {
	best := map[string]int{} // key -> index in out
	var out []mock.Scored
	for _, s := range in {
		keys := []string{"t:" + titleKey(s.Title)}
		if s.Link != "" {
			keys = append(keys, "l:"+s.Link)
		}
		idx := -1
		for _, k := range keys {
			if i, ok := best[k]; ok {
				idx = i
				break
			}
		}
		if idx >= 0 {
			if s.Score > out[idx].Score {
				out[idx] = s
			}
		} else {
			out = append(out, s)
			idx = len(out) - 1
		}
		for _, k := range keys {
			best[k] = idx
		}
	}
	return out
}

func titleKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127 {
			b.WriteRune(r)
		}
	}
	return b.String()
}
