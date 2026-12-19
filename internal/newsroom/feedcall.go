package newsroom

import (
	"context"
	"time"

	"ergo.services/ergo/gen"

	"github.com/nds9702/ergo_newsletter/internal/feeds"
)

// messageFeed carries the outcome of one source's feed fetch back to its scout.
type messageFeed struct {
	Run      int
	Items    []feeds.Item
	Warnings []string // feeds of the source that failed while others worked
	Err      error
}

// feedCall is an Ergo meta process that downloads the feeds of one source.
// Like modelCall it exists so that blocking network I/O never runs inside an
// actor callback: Start runs on its own goroutine, sends the result to the
// parent scout as an ordinary message and returns. If the scout dies first, the
// meta is terminated with it and the downloads are cancelled.
type feedCall struct {
	proc    gen.MetaProcess
	fetcher *feeds.Fetcher
	source  string // source name without the "scout-" prefix
	run     int
	timeout time.Duration
	ctx     context.Context
	cancel  context.CancelFunc
}

func (m *feedCall) Init(p gen.MetaProcess) error {
	m.proc = p
	m.ctx, m.cancel = context.WithCancel(context.Background())
	return nil
}

func (m *feedCall) Start() error {
	ctx, cancel := context.WithTimeout(m.ctx, m.timeout)
	defer cancel()
	res, err := m.fetcher.FetchSource(ctx, m.source)
	out := messageFeed{Run: m.run, Items: res.Items, Err: err}
	for _, fe := range res.Errors {
		out.Warnings = append(out.Warnings, fe.Error())
	}
	_ = m.proc.Send(m.proc.Parent(), out) // parent gone: nothing to tell
	return nil
}

func (m *feedCall) HandleMessage(from gen.PID, message any) error { return nil }

func (m *feedCall) HandleCall(from gen.PID, ref gen.Ref, request any) (any, error) {
	return nil, nil
}

func (m *feedCall) Terminate(reason error) { m.cancel() }

func (m *feedCall) HandleInspect(from gen.PID, item ...string) map[string]string { return nil }
