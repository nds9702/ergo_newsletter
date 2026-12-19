package events

import (
	"testing"
	"time"
)

func testTopo() Topology {
	return Topology{Nodes: []NodeSpec{{Name: "a", Label: "a", Role: "scout"}, {Name: "b", Label: "b", Role: "analyst"}}}
}

func TestPublishNeverBlocksOnSlowSubscriber(t *testing.T) {
	h := NewHub(testTopo())
	_, cancel := h.Subscribe() // never read
	defer cancel()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 5000; i++ { // far more than the 1024 buffer
			h.Pulse("a", "b", "x")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Pulse blocked on a subscriber that does not read")
	}
}

func TestRestartCounting(t *testing.T) {
	h := NewHub(testTopo())
	h.NodeStarted("a")
	if got := h.Snapshot().Totals.Restarts; got != 0 {
		t.Fatalf("first start counted as restart: %d", got)
	}
	h.NodeCrashed("a", "boom")
	h.NodeStarted("a")
	s := h.Snapshot()
	if s.Totals.Restarts != 1 {
		t.Fatalf("restarts = %d, want 1", s.Totals.Restarts)
	}
	if s.Nodes[0].Restarts != 1 || s.Nodes[0].State != StateIdle {
		t.Fatalf("node state after restart: %+v", s.Nodes[0])
	}
}

func TestTokensAndCost(t *testing.T) {
	h := NewHub(testTopo())
	h.Tokens("a", 1_000_000, 1_000_000)
	got := h.Snapshot().Totals.CostUSD
	if want := ErgoInPerM + ErgoOutPerM; got != want {
		t.Fatalf("cost = %v, want %v", got, want)
	}
}

func TestSnapshotKeepsLastLogsAndDigest(t *testing.T) {
	h := NewHub(testTopo())
	for i := 0; i < 100; i++ {
		h.Logf("info", "a", "line %d", i)
	}
	h.Digest(1, []DigestItem{{Rank: 1, Title: "x"}}, "# briefing", false, 10, 5)
	s := h.Snapshot()
	if len(s.Logs) != 60 {
		t.Fatalf("kept %d logs, want 60", len(s.Logs))
	}
	if s.Digest == nil || len(s.Digest.Items) != 1 || s.Totals.MonoIn != 10 || s.Digest.Text != "# briefing" {
		t.Fatalf("digest not recorded: %+v", s.Digest)
	}
}

func TestModeIsInSnapshot(t *testing.T) {
	h := NewHub(testTopo())
	if h.Snapshot().Mode.Live {
		t.Fatal("default mode must be mock")
	}
	h.SetMode(ModeInfo{Live: true, Provider: "Amazon Bedrock", Model: "global.amazon.ergo-1.0", Region: "eu-central-1", BudgetUSD: 1})
	m := h.Snapshot().Mode
	if !m.Live || m.Model != "global.amazon.ergo-1.0" || m.Region != "eu-central-1" {
		t.Fatalf("mode = %+v", m)
	}
}
