package newsroom

import (
	"github.com/nds9702/ergo_newsletter/internal/events"
	"github.com/nds9702/ergo_newsletter/internal/mock"
)

// Node names double as registered Ergo process names.
const (
	NodeCron        = "cron"
	NodeWeb         = "web" // where the news comes from: fictional generator or real RSS feeds
	NodeCoordinator = "coordinator"
	NodeChaos       = "chaos"
	NodeAlerts      = "cron-alerts"
	NodeEditor      = "editor"
	NodeBedrock     = "bedrock"
	NodeDigest      = "digest"
	NodeRootSup     = "newsroom_sup"
	NodeIngestSup   = "ingest_sup"
	NodeAnalysisSup = "analysis_sup"
)

var Analysts = []string{"analyst-1", "analyst-2"}

// Topology positions are in the unit square; the dashboard scales them.
func Topology() events.Topology {
	t := events.Topology{}
	add := func(name, label, role string, x, y float64) {
		t.Nodes = append(t.Nodes, events.NodeSpec{Name: name, Label: label, Role: role, X: x, Y: y})
	}
	edge := func(from, to, kind string) { t.Edges = append(t.Edges, events.Edge{From: from, To: to, Kind: kind}) }

	add(NodeCron, "cron 06:30", "trigger", 0.05, 0.30)
	add(NodeCoordinator, "coordinator", "core", 0.20, 0.50)
	add(NodeChaos, "chaos", "chaos", 0.05, 0.80)
	add(NodeWeb, "news source", "web", 0.22, 0.24)
	add(NodeAlerts, "cron-alerts", "alert", 0.20, 0.88)
	add(NodeRootSup, "newsroom_sup", "sup", 0.20, 0.08)
	add(NodeIngestSup, "ingest_sup", "sup", 0.40, 0.04)
	add(NodeAnalysisSup, "analysis_sup", "sup", 0.66, 0.04)

	for i, s := range mock.Sources {
		y := 0.15 + float64(i)*0.145
		add(s.Name, s.Name[len("scout-"):], "scout", 0.40, y)
		edge(NodeIngestSup, s.Name, "supervise")
		edge(NodeCoordinator, s.Name, "data")
		edge(NodeWeb, s.Name, "data")
		edge(s.Name, Analysts[i%2], "data")
	}
	add(Analysts[0], "analyst-1", "analyst", 0.64, 0.34)
	add(Analysts[1], "analyst-2", "analyst", 0.64, 0.66)
	add(NodeBedrock, "Amazon Ergo-1.0", "model", 0.83, 0.20)
	add(NodeEditor, "editor", "editor", 0.82, 0.58)
	add(NodeDigest, "briefing", "output", 0.94, 0.84)

	edge(NodeCron, NodeCoordinator, "data")
	edge(NodeRootSup, NodeIngestSup, "supervise")
	edge(NodeRootSup, NodeAnalysisSup, "supervise")
	edge(NodeRootSup, NodeCoordinator, "supervise")
	edge(NodeRootSup, NodeChaos, "supervise")
	edge(NodeRootSup, NodeAlerts, "supervise")
	edge(NodeAnalysisSup, Analysts[0], "supervise")
	edge(NodeAnalysisSup, Analysts[1], "supervise")
	edge(NodeAnalysisSup, NodeEditor, "supervise")
	for _, a := range Analysts {
		edge(a, NodeBedrock, "data")
		edge(a, NodeEditor, "data")
	}
	edge(NodeCoordinator, NodeEditor, "data")
	edge(NodeEditor, NodeBedrock, "data")
	edge(NodeEditor, NodeDigest, "data")
	return t
}
