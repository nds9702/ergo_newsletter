package newsroom

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ergo.services/ergo/gen"

	"github.com/nds9702/ergo_newsletter/internal/bench"
	"github.com/nds9702/ergo_newsletter/internal/events"
	"github.com/nds9702/ergo_newsletter/internal/mock"
)

var nodeSeq atomic.Int32

// start boots a real Ergo node with the whole supervision tree. Telemetry is
// read from the hub, never by polling Node.ProcessPID (Ergo v1.999.330 has a
// data race there while a supervisor respawns a registered name).
func start(t *testing.T, o Options) *Newsroom {
	t.Helper()
	o.Name = fmt.Sprintf("nrtest%d@localhost", nodeSeq.Add(1))
	if o.Speed == 0 {
		o.Speed = 25
	}
	nr, err := Start(o)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(nr.Stop)
	return nr
}

func waitFor(t *testing.T, ch <-chan events.Event, d time.Duration, what string, match func(events.Event) bool) events.Event {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case e := <-ch:
			if match(e) {
				return e
			}
		case <-deadline:
			t.Fatalf("timed out after %v waiting for %s", d, what)
		}
	}
}

// estimatedSwarmTokens prices the benchmark plan with the app's own estimator,
// call by call, the way the actors do.
func estimatedSwarmTokens(p bench.Plan) (in, out int) {
	for _, c := range p.Calls {
		if c.Arch != "swarm" {
			continue
		}
		for _, id := range c.In {
			in += mock.EstimateTokens(p.Texts[id])
		}
		for _, id := range c.Out {
			out += mock.EstimateTokens(p.Texts[id])
		}
	}
	return
}

func TestFullRunPublishesBriefingAndMatchesBenchmarkPlan(t *testing.T) {
	nr := start(t, Options{})
	ch, cancel := nr.Hub.Subscribe()
	defer cancel()
	if err := nr.Run("test"); err != nil {
		t.Fatal(err)
	}
	d := waitFor(t, ch, 15*time.Second, "the briefing", func(e events.Event) bool { return e.Kind == events.KindDigest })
	if d.Degraded {
		t.Fatal("a clean run must not be degraded")
	}
	if len(d.Items) != 10 {
		t.Fatalf("briefing has %d items, want 10", len(d.Items))
	}
	for i := 1; i < len(d.Items); i++ {
		if d.Items[i-1].Score < d.Items[i].Score {
			t.Fatal("briefing is not ranked by score")
		}
	}

	// The app's token bookkeeping must agree with the benchmark's plan.
	wantIn, wantOut := estimatedSwarmTokens(bench.BuildPlan(1))
	got := d.Totals
	if got.TokensIn != wantIn || got.TokensOut != wantOut {
		t.Fatalf("app booked %d in / %d out tokens, benchmark plan says %d / %d", got.TokensIn, got.TokensOut, wantIn, wantOut)
	}
	if got.Digests != 1 || got.Runs != 1 || got.MonoIn == 0 {
		t.Fatalf("unexpected totals: %+v", got)
	}
}

func TestCrashedScoutIsRestartedBySupervisor(t *testing.T) {
	nr := start(t, Options{})
	ch, cancel := nr.Hub.Subscribe()
	defer cancel()
	victim := "scout-eu-telco"
	if err := nr.Node.Send(gen.Atom(victim), MessageCrash{Reason: "test crash"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, 5*time.Second, "crash", func(e events.Event) bool {
		return e.Kind == events.KindState && e.Node == victim && e.State == events.StateCrashed
	})
	waitFor(t, ch, 5*time.Second, "restart", func(e events.Event) bool {
		return e.Kind == events.KindState && e.Node == victim && e.State == events.StateIdle && e.Label == "restarted"
	})
	if got := nr.Hub.Snapshot().Totals.Restarts; got != 1 {
		t.Fatalf("restarts = %d, want 1", got)
	}

	// The restarted scout still does its job.
	if err := nr.Run("after-restart"); err != nil {
		t.Fatal(err)
	}
	d := waitFor(t, ch, 15*time.Second, "briefing after restart", func(e events.Event) bool { return e.Kind == events.KindDigest })
	if d.Degraded {
		t.Fatal("run after a clean restart should not be degraded")
	}
}

func TestThrottledModelDegradesBriefingInsteadOfHanging(t *testing.T) {
	nr := start(t, Options{})
	ch, cancel := nr.Hub.Subscribe()
	defer cancel()
	if err := nr.Throttle(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, 3*time.Second, "throttle log", func(e events.Event) bool {
		return e.Kind == events.KindLog && strings.Contains(e.Text, "will throttle")
	})
	if err := nr.Run("throttled"); err != nil {
		t.Fatal(err)
	}
	d := waitFor(t, ch, 15*time.Second, "degraded briefing", func(e events.Event) bool { return e.Kind == events.KindDigest })
	if !d.Degraded {
		t.Fatal("a run that lost batches must be marked degraded")
	}
	if got := nr.Hub.Snapshot().Totals.Restarts; got < 1 {
		t.Fatalf("throttled analysts should have been restarted, restarts = %d", got)
	}
}

func TestCronJobIsRegistered(t *testing.T) {
	nr := start(t, Options{})
	jobs := nr.Node.Cron().Info().Jobs
	if len(jobs) != 1 || string(jobs[0].Name) != "daily-digest" {
		t.Fatalf("cron jobs = %+v", jobs)
	}
}
