// Command newsroom runs Ergo Newsroom in mock mode: an Ergo node with a
// supervised agent swarm, a browser dashboard and a terminal dashboard. Mock
// mode makes no model calls and needs no AWS key.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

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
	flag.Parse()

	if *mode != "web" && *mode != "tui" && *mode != "both" {
		fmt.Fprintln(os.Stderr, "mode must be web, tui or both")
		os.Exit(2)
	}

	nr, err := newsroom.Start(newsroom.Options{
		Speed:    *speed,
		OutDir:   *out,
		CronSpec: *cronSpec,
		Verbose:  *verbose && *mode == "web",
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

	webErr := make(chan error, 1)
	if *mode == "web" || *mode == "both" {
		go func() { webErr <- web.Serve(ctx, *addr, web.Handler(nr.Hub, nr)) }()
		if *mode == "web" {
			fmt.Printf("Ergo Newsroom (mock mode) is running: open http://%s\n", *addr)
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
