// Package tui is the terminal dashboard, built on Bubble Tea. It mirrors the
// browser view: agents with live state, an activity ribbon of messages in
// flight, token meters and the supervision log.
package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/nds9702/ergo_newsletter/internal/events"
	"github.com/nds9702/ergo_newsletter/internal/newsroom"
)

var (
	cCyan   = lipgloss.Color("45")
	cGreen  = lipgloss.Color("49")
	cAmber  = lipgloss.Color("214")
	cRed    = lipgloss.Color("203")
	cViolet = lipgloss.Color("141")
	cPink   = lipgloss.Color("212")
	cDim    = lipgloss.Color("244")

	title = lipgloss.NewStyle().Bold(true).Foreground(cCyan)
	dim   = lipgloss.NewStyle().Foreground(cDim)
	box   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("238")).Padding(0, 1)
)

type eventMsg events.Event
type tickMsg time.Time

type ribbon struct {
	text string
	at   time.Time
}

type Model struct {
	hub     *events.Hub
	ctl     newsroom.Controller
	ch      <-chan events.Event
	cancel  func()
	snap    events.Snapshot
	nodes   map[string]*events.NodeInfo
	totals  events.Totals
	logs    []string
	ribbons []ribbon
	digest  []events.DigestItem
	frame   int
	w, h    int
	crashed map[string]time.Time
}

func New(hub *events.Hub, ctl newsroom.Controller) *Model {
	ch, cancel := hub.Subscribe()
	m := &Model{hub: hub, ctl: ctl, ch: ch, cancel: cancel, nodes: map[string]*events.NodeInfo{}, crashed: map[string]time.Time{}}
	m.snap = hub.Snapshot()
	for i := range m.snap.Nodes {
		n := m.snap.Nodes[i]
		m.nodes[n.Name] = &n
	}
	m.totals = m.snap.Totals
	if m.snap.Digest != nil {
		m.digest = m.snap.Digest.Items
	}
	for _, l := range m.snap.Logs {
		m.logs = append(m.logs, fmt.Sprintf("%s  %s", l.At.Format("15:04:05"), l.Text))
	}
	return m
}

func (m *Model) waitEvent() tea.Cmd {
	return func() tea.Msg { return eventMsg(<-m.ch) }
}

func tick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *Model) Init() tea.Cmd { return tea.Batch(m.waitEvent(), tick()) }

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = v.Width, v.Height
	case tea.KeyMsg:
		switch v.String() {
		case "q", "ctrl+c", "esc":
			m.cancel()
			return m, tea.Quit
		case "r":
			_ = m.ctl.Run("keyboard")
		case "c":
			_ = m.ctl.Chaos()
		case "t":
			_ = m.ctl.Throttle()
		}
	case tickMsg:
		m.frame++
		return m, tick()
	case eventMsg:
		m.apply(events.Event(v))
		return m, m.waitEvent()
	}
	return m, nil
}

func (m *Model) apply(e events.Event) {
	switch e.Kind {
	case events.KindState:
		if n, ok := m.nodes[e.Node]; ok {
			n.State, n.Restarts = e.State, e.Restarts
			if e.State == events.StateCrashed {
				m.crashed[e.Node] = e.At
			}
		}
	case events.KindPulse:
		m.ribbons = append(m.ribbons, ribbon{fmt.Sprintf("%s -> %s  %s", e.From, e.To, e.Label), e.At})
		if len(m.ribbons) > 6 {
			m.ribbons = m.ribbons[len(m.ribbons)-6:]
		}
	case events.KindLog:
		m.logs = append(m.logs, fmt.Sprintf("%s  %s", e.At.Format("15:04:05"), e.Text))
		if len(m.logs) > 40 {
			m.logs = m.logs[len(m.logs)-40:]
		}
	case events.KindDigest:
		m.digest = e.Items
	}
	if e.Totals != nil {
		m.totals = *e.Totals
	}
}

// modeLine is the header badge: mock mode is amber and quiet, live mode is red.
func (m *Model) modeLine() string {
	md := m.snap.Mode
	var s string
	if md.Live {
		s = lipgloss.NewStyle().Foreground(cRed).Bold(true).Render(fmt.Sprintf("LIVE: %s / %s / %s", md.Provider, md.Model, md.Region))
	} else {
		s = lipgloss.NewStyle().Foreground(cAmber).Render("mock mode: no model calls, no AWS key")
	}
	if md.News == "rss" {
		return s + "  " + lipgloss.NewStyle().Foreground(cGreen).Bold(true).Render(fmt.Sprintf("news: %d real RSS feeds", md.Feeds))
	}
	return s + "  " + lipgloss.NewStyle().Foreground(cAmber).Render("news: fictional")
}

func (m *Model) modelLabel() string {
	if m.snap.Mode.Live {
		return "Amazon Ergo-1.0"
	}
	return "Amazon Ergo-1.0 (mock)"
}

func (m *Model) tokenNote() string {
	if m.snap.Mode.Live {
		return "swarm = tokens billed by Bedrock; 1 prompt = estimate; Ergo-1.0 list prices"
	}
	return "simulated counts at Ergo-1.0 list prices"
}

var spin = []string{"|", "/", "-", "\\"}

func (m *Model) cell(name, label string) string {
	n := m.nodes[name]
	if n == nil {
		return label
	}
	var g string
	var col lipgloss.Color
	switch n.State {
	case events.StateWorking:
		g, col = spin[m.frame%len(spin)], cGreen
	case events.StateCrashed:
		g, col = "x", cRed
	default:
		g, col = "o", cDim
	}
	s := lipgloss.NewStyle().Foreground(col).Render(g) + " " + label
	if n.Restarts > 0 {
		s += lipgloss.NewStyle().Foreground(cAmber).Render(fmt.Sprintf(" r%d", n.Restarts))
	}
	return s
}

func bar(frac float64, width int, col lipgloss.Color) string {
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	f := int(frac * float64(width))
	return lipgloss.NewStyle().Foreground(col).Render(strings.Repeat("#", f)) + dim.Render(strings.Repeat(".", width-f))
}

func (m *Model) View() string {
	var b strings.Builder
	b.WriteString(title.Render("ERGO NEWSROOM") + "  " + m.modeLine() + "\n")
	b.WriteString(dim.Render("r run digest   c crash a random agent   t throttle model (429)   q quit") + "\n\n")

	var scouts []string
	for _, n := range m.snap.Nodes {
		if n.Role == "scout" {
			scouts = append(scouts, m.cell(n.Name, n.Label))
		}
	}
	sup := []string{m.cell(newsroom.NodeRootSup, "newsroom_sup"), m.cell(newsroom.NodeIngestSup, "ingest_sup"), m.cell(newsroom.NodeAnalysisSup, "analysis_sup")}
	core := []string{m.cell(newsroom.NodeCron, "cron"), m.cell(newsroom.NodeCoordinator, "coordinator"), m.cell(newsroom.NodeChaos, "chaos"), m.cell(newsroom.NodeAlerts, "cron-alerts")}
	ana := []string{m.cell("analyst-1", "analyst-1"), m.cell("analyst-2", "analyst-2"), m.cell(newsroom.NodeEditor, "editor"), m.cell(newsroom.NodeBedrock, m.modelLabel())}

	b.WriteString(box.Render(
		dim.Render("supervisors  ")+strings.Join(sup, "   ")+"\n"+
			dim.Render("control      ")+strings.Join(core, "   ")+"\n"+
			dim.Render("scouts       ")+strings.Join(scouts[:min(3, len(scouts))], "   ")+"\n"+
			dim.Render("             ")+strings.Join(scouts[min(3, len(scouts)):], "   ")+"\n"+
			dim.Render("analysis     ")+strings.Join(ana, "   ")) + "\n")

	// ribbon of recent messages
	var rb []string
	for _, r := range m.ribbons {
		age := time.Since(r.at)
		st := lipgloss.NewStyle().Foreground(cCyan)
		if age > 2*time.Second {
			st = dim
		}
		rb = append(rb, st.Render("  "+r.text))
	}
	for len(rb) < 6 {
		rb = append(rb, "")
	}
	b.WriteString(box.Render(dim.Render("messages in flight")+"\n"+strings.Join(rb, "\n")) + "\n")

	t := m.totals
	sw, mo := float64(t.TokensIn+t.TokensOut), float64(t.MonoIn+t.MonoOut)
	mx := max(sw, mo, 1)
	b.WriteString(box.Render(
		fmt.Sprintf("runs %d   briefings %d   restarts %d\n", t.Runs, t.Digests, t.Restarts)+
			fmt.Sprintf("swarm    %s %8.0f tok  $%.4f\n", bar(sw/mx, 28, cCyan), sw, t.CostUSD)+
			fmt.Sprintf("1 prompt %s %8.0f tok  $%.4f\n", bar(mo/mx, 28, cPink), mo, t.MonoCost)+
			dim.Render(m.tokenNote())) + "\n")

	if len(m.digest) > 0 {
		var d []string
		for i, it := range m.digest {
			if i >= 5 {
				break
			}
			d = append(d, fmt.Sprintf("%2d. %s %s", it.Rank, trunc(it.Title, 66), lipgloss.NewStyle().Foreground(cGreen).Render(fmt.Sprint(it.Score))))
		}
		b.WriteString(box.Render(dim.Render("latest briefing (top 5)")+"\n"+strings.Join(d, "\n")) + "\n")
	}

	from := max(0, len(m.logs)-7)
	b.WriteString(dim.Render(strings.Join(m.logs[from:], "\n")) + "\n")
	return b.String()
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// Run starts the terminal UI and blocks until the user quits.
func Run(hub *events.Hub, ctl newsroom.Controller) error {
	p := tea.NewProgram(New(hub, ctl), tea.WithAltScreen())
	_, err := p.Run()
	return err
}
