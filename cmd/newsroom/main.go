// Command newsroom runs Ergo Newsroom: an Ergo node with a supervised agent
// swarm, a browser dashboard and a terminal dashboard.
//
// By default it runs in mock mode, which makes no model calls and needs no AWS
// key. With --live the analysts and the editor call Amazon Ergo-1.0 on Amazon
// Bedrock, and only that model.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nds9702/ergo_newsletter/internal/events"
	"github.com/nds9702/ergo_newsletter/internal/llm"
	"github.com/nds9702/ergo_newsletter/internal/newsroom"
	"github.com/nds9702/ergo_newsletter/internal/tui"
	"github.com/nds9702/ergo_newsletter/internal/web"
)

func main() {
	mode := flag.String("mode", "web", "interface: web, tui or both")
	addr := flag.String("addr", "127.0.0.1:8080", "dashboard address (keep it on loopback: there is no login)")
	speed := flag.Float64("speed", 1, "time scale for simulated latency (2 = twice as fast)")
	out := flag.String("out", "", "directory for briefing-run-N.md files (empty = do not write files)")
	cronSpec := flag.String("cron", "30 6 * * *", "crontab spec for the daily digest job")
	demo := flag.Bool("demo", false, "run a digest every 20s and crash a random agent every 45s")
	verbose := flag.Bool("verbose", false, "show Ergo's own log output (use with --mode web)")
	live := flag.Bool("live", false, "call Amazon Ergo-1.0 on Amazon Bedrock instead of the mock model (costs money; needs AWS_BEARER_TOKEN_BEDROCK)")
	region := flag.String("region", "", "AWS Region for --live (default: $AWS_REGION)")
	modelID := flag.String("model", "global.amazon.ergo-1.0", "Bedrock model id for --live; only Amazon Ergo ids are accepted")
	maxCost := flag.Float64("max-cost", 1.00, "stop calling the model after this many US dollars (--live)")
	deadline := flag.Duration("deadline", 0, "how long the editor waits for analysts (default 14s mock, 3m live)")
	once := flag.Bool("once", false, "run one digest, print the briefing and totals, then exit")
	flag.Parse()

	if *mode != "web" && *mode != "tui" && *mode != "both" {
		fmt.Fprintln(os.Stderr, "mode must be web, tui or both")
		os.Exit(2)
	}
	if *live && *demo {
		fmt.Fprintln(os.Stderr, "--demo runs a digest every 20 seconds, which would spend real money; it is refused with --live.\nUse the Run digest button, --once, or the daily cron job.")
		os.Exit(2)
	}
	if *once && *mode == "tui" {
		fmt.Fprintln(os.Stderr, "--once prints to the terminal; use --mode web with it")
		os.Exit(2)
	}

	var model llm.Client
	dl := *deadline
	if *live {
		// The key is read here, from the environment only, and handed to the
		// client. It is never printed, never stored in an Ergo environment and
		// never part of a flag.
		r := *region
		if r == "" {
			r = os.Getenv("AWS_REGION")
		}
		b, err := llm.NewBedrock(llm.Config{Region: r, ModelID: *modelID, APIKey: os.Getenv("AWS_BEARER_TOKEN_BEDROCK")})
		if err != nil {
			fmt.Fprintln(os.Stderr, "cannot start live mode:", err)
			os.Exit(2)
		}
		model = llm.WithBudget(b, *maxCost)
		if dl == 0 {
			dl = 3 * time.Minute
		}
		i := b.Info()
		fmt.Printf("LIVE MODE: calling %s in %s (%s) on %s.\n", "Amazon Ergo-1.0", i.Region, i.ModelID, i.Provider)
		fmt.Printf("Price $%.2f in / $%.2f out per million tokens. One digest is about 10,000 tokens, roughly 2 US cents.\n", llm.InPerM, llm.OutPerM)
		fmt.Printf("Spending limit for this process: $%.2f. The scouts still produce fictional headlines.\n", *maxCost)
		if *speed != 1 {
			fmt.Println("--speed is ignored in live mode.")
		}
	}

	nr, err := newsroom.Start(newsroom.Options{
		Speed:     *speed,
		OutDir:    *out,
		CronSpec:  *cronSpec,
		Verbose:   *verbose && *mode == "web",
		Deadline:  dl,
		Model:     model,
		BudgetUSD: *maxCost,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot start Ergo node:", err)
		os.Exit(1)
	}
	defer nr.Stop()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *demo {
		go func() {
			run, chaos := time.NewTicker(20*time.Second), time.NewTicker(45*time.Second)
			defer run.Stop()
			defer chaos.Stop()
			_ = nr.Run("demo")
			for {
				select {
				case <-ctx.Done():
					return
				case <-run.C:
					_ = nr.Run("demo")
				case <-chaos.C:
					_ = nr.Chaos()
				}
			}
		}()
	}

	if *once {
		os.Exit(runOnce(ctx, nr, dl))
	}

	webErr := make(chan error, 1)
	if *mode == "web" || *mode == "both" {
		go func() { webErr <- web.Serve(ctx, *addr, web.Handler(nr.Hub, nr)) }()
		if *mode == "web" {
			name := "mock mode"
			if *live {
				name = "LIVE mode"
			}
			fmt.Printf("Ergo Newsroom (%s) is running: open http://%s\n", name, *addr)
			fmt.Println("Press Ctrl+C to stop.")
		}
	}

	switch *mode {
	case "tui", "both":
		if err := tui.Run(nr.Hub, nr); err != nil {
			fmt.Fprintln(os.Stderr, "terminal UI error:", err)
		}
		stop()
	default:
		select {
		case <-ctx.Done():
		case err := <-webErr:
			if err != nil {
				fmt.Fprintln(os.Stderr, "web server error:", err)
				os.Exit(1)
			}
		}
	}
}

// runOnce triggers one digest, waits for it and prints the result. The exit
// code is 0 for a complete briefing, 3 for a degraded one and 1 for a timeout.
func runOnce(ctx context.Context, nr *newsroom.Newsroom, deadline time.Duration) int {
	ch, cancel := nr.Hub.Subscribe()
	defer cancel()
	if err := nr.Run("once"); err != nil {
		fmt.Fprintln(os.Stderr, "cannot start the run:", err)
		return 1
	}
	if deadline == 0 {
		deadline = 14 * time.Second
	}
	timeout := time.After(deadline + 5*time.Minute)
	for {
		select {
		case <-ctx.Done():
			return 1
		case <-timeout:
			fmt.Fprintln(os.Stderr, "timed out waiting for the briefing")
			return 1
		case e := <-ch:
			switch e.Kind {
			case events.KindLog:
				if e.Level == "error" || e.Level == "warning" || strings.HasPrefix(e.Text, "usage:") {
					fmt.Fprintf(os.Stderr, "%s: %s\n", e.Level, e.Text)
				}
			case events.KindDigest:
				fmt.Println()
				fmt.Println(e.Text)
				t := e.Totals
				fmt.Printf("---\nswarm tokens: %d in, %d out, cost $%.4f (%s)\n", t.TokensIn, t.TokensOut, t.CostUSD, tokenSource(nr.Hub.Snapshot().Mode))
				fmt.Printf("one big prompt (estimate): %d in, %d out, $%.4f\n", t.MonoIn, t.MonoOut, t.MonoCost)
				if e.Degraded {
					fmt.Println("degraded: some sources or the editor did not complete")
					return 3
				}
				return 0
			}
		}
	}
}

func tokenSource(m events.ModeInfo) string {
	if m.Live {
		return "usage billed by Bedrock"
	}
	return "simulated"
}
