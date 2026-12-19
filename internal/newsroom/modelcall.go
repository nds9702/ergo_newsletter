package newsroom

import (
	"context"
	"time"

	"ergo.services/ergo/gen"

	"github.com/nds9702/ergo_newsletter/internal/llm"
	"github.com/nds9702/ergo_newsletter/internal/mock"
)

// messageLive carries the outcome of one live model call back to the actor
// that asked for it. The fields describing the request are echoed so the actor
// keeps no per-call table.
type messageLive struct {
	Kind     string // "analyst" or "editor"
	Run      int
	Source   string
	Items    []mock.Headline // analyst: the batch that was sent
	Top      []mock.Scored   // editor: the ten items the briefing is about
	Degraded bool            // editor: some batches never arrived
	Resp     llm.Response
	Err      error
}

// modelCall is an Ergo meta process that performs one blocking model call.
//
// Ergo's rule is that an actor callback must never block for long, and a
// Bedrock call takes seconds. Meta processes are the framework's bridge for
// blocking I/O: Start runs on its own goroutine, sends the result to the
// parent actor as an ordinary message, and returns, which ends the meta. A meta
// is owned by its parent, so if the parent crashes the meta is terminated and
// its context cancelled, and the in-flight HTTP request is abandoned.
type modelCall struct {
	proc    gen.MetaProcess
	client  llm.Client
	req     llm.Request
	timeout time.Duration
	result  messageLive
	ctx     context.Context
	cancel  context.CancelFunc
}

func (m *modelCall) Init(p gen.MetaProcess) error {
	m.proc = p
	m.ctx, m.cancel = context.WithCancel(context.Background())
	return nil
}

func (m *modelCall) Start() error {
	ctx, cancel := context.WithTimeout(m.ctx, m.timeout)
	defer cancel()
	resp, err := m.client.Complete(ctx, m.req)
	out := m.result
	out.Resp, out.Err = resp, err
	_ = m.proc.Send(m.proc.Parent(), out) // parent gone: nothing to tell
	return nil
}

func (m *modelCall) HandleMessage(from gen.PID, message any) error { return nil }

func (m *modelCall) HandleCall(from gen.PID, ref gen.Ref, request any) (any, error) {
	return nil, nil
}

func (m *modelCall) Terminate(reason error) { m.cancel() }

func (m *modelCall) HandleInspect(from gen.PID, item ...string) map[string]string { return nil }

// callModel starts a modelCall owned by the calling actor.
func (b *base) callModel(req llm.Request, tmpl messageLive) error {
	_, err := b.SpawnMeta(&modelCall{client: b.env.Model, req: req, timeout: b.env.callTimeout(), result: tmpl}, gen.MetaOptions{})
	return err
}
