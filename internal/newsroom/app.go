package newsroom

import (
	"errors"
	"time"

	"ergo.services/ergo"
	"ergo.services/ergo/act"
	"ergo.services/ergo/app"
	"ergo.services/ergo/gen"

	"github.com/nds9702/ergo_newsletter/internal/events"
	"github.com/nds9702/ergo_newsletter/internal/feeds"
	"github.com/nds9702/ergo_newsletter/internal/llm"
	"github.com/nds9702/ergo_newsletter/internal/mock"
)

// sup is a generic one-for-one supervisor whose children come from a closure.
type sup struct {
	act.Supervisor
	env      *Env
	name     string
	children func() []act.SupervisorChildSpec
}

func newSup(env *Env, name string, children func() []act.SupervisorChildSpec) gen.ProcessFactory {
	return func() gen.ProcessBehavior { return &sup{env: env, name: name, children: children} }
}

func (s *sup) Init(args ...any) (act.SupervisorSpec, error) {
	s.env.Hub.NodeStarted(s.name)
	return act.SupervisorSpec{
		Type:     act.SupervisorTypeOneForOne,
		Children: s.children(),
		Restart: act.SupervisorRestart{
			Strategy:  act.SupervisorStrategyTransient,
			Intensity: 10,
			Period:    5,
		},
	}, nil
}

func (s *sup) Terminate(reason error) {
	if reason == nil || errors.Is(reason, gen.TerminateReasonNormal) || errors.Is(reason, gen.TerminateReasonShutdown) {
		return
	}
	s.env.Hub.NodeCrashed(s.name, reason.Error())
}

func child(env *Env, name string, f gen.ProcessFactory) act.SupervisorChildSpec {
	return act.SupervisorChildSpec{Name: gen.Atom(name), Factory: f, Args: []any{env, name}}
}

// Application is the Ergo application that owns the supervision tree.
type Application struct {
	app.Application
	env *Env
}

func createApplication(env *Env) gen.ApplicationBehavior { return &Application{env: env} }

func (a *Application) Load(args ...any) (gen.ApplicationSpec, error) {
	env := a.env
	ingest := newSup(env, NodeIngestSup, func() []act.SupervisorChildSpec {
		var cs []act.SupervisorChildSpec
		for _, s := range mock.Sources {
			cs = append(cs, child(env, s.Name, createScout))
		}
		return cs
	})
	analysis := newSup(env, NodeAnalysisSup, func() []act.SupervisorChildSpec {
		return []act.SupervisorChildSpec{
			child(env, Analysts[0], createAnalyst),
			child(env, Analysts[1], createAnalyst),
			child(env, NodeEditor, createEditor),
		}
	})
	root := newSup(env, NodeRootSup, func() []act.SupervisorChildSpec {
		return []act.SupervisorChildSpec{
			{Name: NodeIngestSup, Factory: ingest},
			{Name: NodeAnalysisSup, Factory: analysis},
			child(env, NodeAlerts, createAlerts),
			child(env, NodeCoordinator, createCoordinator),
			child(env, NodeChaos, createChaos),
		}
	})
	return gen.ApplicationSpec{
		Name:        "newsroom",
		Description: "Ergo Newsroom: scouts, analysts and an editor under supervision",
		Version:     gen.Version{Name: "newsroom", Release: "0.1.0"},
		Mode:        gen.ApplicationModeTransient,
		Group:       []gen.ApplicationMemberSpec{{Factory: root, Name: NodeRootSup}},
	}, nil
}

// Options configures a Newsroom node.
type Options struct {
	Name     string         // node name, default newsroom@localhost
	Speed    float64        // latency scale, default 1
	OutDir   string         // briefing output directory; empty disables files
	CronSpec string         // crontab spec for the daily job, default 30 6 * * *
	Location *time.Location // cron timezone, default Europe/Zurich
	Verbose  bool           // keep Ergo's own console logger on
	Deadline time.Duration  // editor waits this long for batches

	// Model, when set, makes the analysts and the editor call a real model.
	Model       llm.Client
	CallTimeout time.Duration // upper bound for one live call including retries
	BudgetUSD   float64       // shown on the dashboards; enforced by llm.WithBudget

	// Feeds, when set, makes the scouts read real RSS and Atom feeds.
	Feeds *feeds.Fetcher
}

// Newsroom is a running node plus its telemetry hub.
type Newsroom struct {
	Node gen.Node
	Hub  *events.Hub
}

// Start boots the Ergo node, the supervision tree and the cron job.
func Start(o Options) (*Newsroom, error) {
	if o.Name == "" {
		o.Name = "newsroom@localhost"
	}
	if o.Speed <= 0 {
		o.Speed = 1
	}
	if o.CronSpec == "" {
		o.CronSpec = "30 6 * * *"
	}
	if o.Location == nil {
		if loc, err := time.LoadLocation("Europe/Zurich"); err == nil {
			o.Location = loc
		}
	}
	hub := events.NewHub(Topology())
	env := &Env{Hub: hub, Speed: o.Speed, OutDir: o.OutDir, Deadline: o.Deadline, Model: o.Model, CallTimeout: o.CallTimeout, Feeds: o.Feeds}
	mode := events.ModeInfo{News: "fictional"}
	if o.Feeds != nil {
		mode.News = "rss"
		for _, s := range o.Feeds.Config().Sources {
			mode.Feeds += len(s.Feeds)
		}
	}
	if o.Model != nil {
		i := o.Model.Info()
		mode.Live, mode.Provider, mode.Model, mode.Region, mode.BudgetUSD = true, i.Provider, i.ModelID, i.Region, o.BudgetUSD
		env.Speed = 1 // real latency is real: never scale it
	}
	hub.SetMode(mode)

	nopts := gen.NodeOptions{
		Applications: []gen.ApplicationBehavior{createApplication(env)},
		Cron: gen.CronOptions{Jobs: []gen.CronJob{{
			Name:     "daily-digest",
			Spec:     o.CronSpec,
			Location: o.Location,
			Action:   gen.CreateCronActionMessage(gen.Atom(NodeCoordinator), gen.MessagePriorityNormal),
			Fallback: gen.ProcessFallback{Enable: true, Name: NodeAlerts, Tag: "daily-digest"},
		}}},
	}
	// A single-node app: no distribution, so no listening ports.
	nopts.Network.Mode = gen.NetworkModeDisabled
	if !o.Verbose {
		nopts.Log.Level = gen.LogLevelDisabled
	}
	node, err := ergo.StartNode(gen.Atom(o.Name), nopts)
	if err != nil {
		return nil, err
	}
	return &Newsroom{Node: node, Hub: hub}, nil
}

// Run triggers a digest run now.
func (n *Newsroom) Run(trigger string) error {
	return n.Node.Send(gen.Atom(NodeCoordinator), MessageRun{Trigger: trigger})
}

// Chaos crashes one random agent.
func (n *Newsroom) Chaos() error { return n.Node.Send(gen.Atom(NodeChaos), MessageChaos{}) }

// Throttle makes each analyst's next model call fail with a 429.
func (n *Newsroom) Throttle() error {
	var err error
	for _, a := range Analysts {
		if e := n.Node.Send(gen.Atom(a), MessageThrottle{Calls: 1}); e != nil {
			err = e
		}
	}
	return err
}

// Stop shuts the node down.
func (n *Newsroom) Stop() { n.Node.Stop() }

// Controller is what the interfaces need from a Newsroom.
type Controller interface {
	Run(trigger string) error
	Chaos() error
	Throttle() error
}
