package newsroom

import "github.com/nds9702/ergo_newsletter/internal/mock"

// Messages are plain local structs. The Newsroom runs on one node, so none of
// them need EDF registration. If an actor ever moves to another node, register
// the types in init() and export every field.

// MessageRun asks the coordinator to start a run (from cron, a button, a timer).
type MessageRun struct{ Trigger string }

// MessageFetch tells a scout to collect its headlines.
type MessageFetch struct{ Run int }

// MessageBatch carries a scout's headlines to an analyst.
type MessageBatch struct {
	Run    int
	Source string
	Items  []mock.Headline
}

// MessageExpect tells the editor how many batches to wait for.
type MessageExpect struct {
	Run     int
	Batches int
	Items   int
}

// MessageScored carries an analyst's scores to the editor.
type MessageScored struct {
	Run    int
	Source string
	Scored []mock.Scored
	Seen   []mock.Headline // every item of the batch, scored or not, for the one-big-prompt estimate
}

// MessageBatchFailed tells the editor that one source's batch will never
// arrive (a live model call failed), so it need not wait for the deadline.
type MessageBatchFailed struct {
	Run    int
	Source string
	Seen   []mock.Headline // items the failed batch held, if any (a failed fetch has none)
}

// MessageCrash makes an actor terminate abnormally (chaos engineering).
type MessageCrash struct{ Reason string }

// MessageChaos asks the chaos actor to crash a random agent.
type MessageChaos struct{}

// MessageThrottle makes an analyst's next Calls model calls fail with a 429.
type MessageThrottle struct{ Calls int }

// Internal self-messages that stand in for "the network call finished".
type messageFetched struct {
	Run   int
	Items []mock.Headline
}

type messageModelDone struct {
	Run    int
	Source string
	Scored []mock.Scored
	Seen   []mock.Headline
	In     int
	Out    int
}

type messageEditorDone struct {
	Run      int
	Top      []mock.Scored
	Degraded bool
	In       int
	Out      int
}

type messageDeadline struct{ Run int }

type messageIdle struct{}
