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
	"unicode"

	"github.com/nds9702/ergo_newsletter/internal/events"
	"github.com/nds9702/ergo_newsletter/internal/feeds"
	"github.com/nds9702/ergo_newsletter/internal/llm"
	"github.com/nds9702/ergo_newsletter/internal/mock"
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
	news := flag.String("news", "fictional", "where the news comes from: fictional (generated) or rss (real feeds, see --feeds)")
	feedsPath := flag.String("feeds", "", "JSON file with the feed list for --news rss (default: the list built into the program)")
	checkFeeds := flag.Bool("check-feeds", false, "download every configured feed once, report what each returned, and exit")
	flag.Parse()

	if *news != "fictional" && *news != "rss" {
		fmt.Fprintln(os.Stderr, "--news must be fictional or rss")
		os.Exit(2)
	}
	var fetcher *feeds.Fetcher
	if *news == "rss" || *checkFeeds {
		f, err := newFetcher(*feedsPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "cannot use the feed list:", err)
			os.Exit(2)
		}
		fetcher = f
	}
	if *checkFeeds {
		os.Exit(runCheckFeeds(fetcher))
	}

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
		fmt.Printf("Spending limit for this process: $%.2f.\n", *maxCost)
		if fetcher == nil {
			fmt.Println("The scouts still produce fictional headlines. Add --news rss to read real feeds.")
		}
		if *speed != 1 {
			fmt.Println("--speed is ignored in live mode.")
		}
	}

	if fetcher != nil {
		n := 0
		for _, s := range fetcher.Config().Sources {
			n += len(s.Feeds)
		}
		fmt.Printf("REAL NEWS: the scouts read %d public RSS/Atom feeds, newest items from the last %d days.\n", n, fetcher.Config().MaxAgeDays)
		if model != nil {
			fmt.Println("Item titles and short snippets from those feeds are sent to Amazon Ergo-1.0 on Bedrock. Nothing else about you or your machine is.")
		} else {
			fmt.Println("The scoring model is still the offline mock, so no model is called and no AWS key is used.")
		}
	}

	nr, err := newsroom.Start(newsroom.Options{
		Feeds:     fetcher,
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
					fmt.Fprintf(os.Stderr, "%s: %s\n", e.Level, plain(e.Text))
				}
			case events.KindDigest:
				fmt.Println()
				fmt.Println(plain(e.Text))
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

// plain removes terminal control characters from text that came from a model,
// whose input came from the web: a hostile feed must not be able to make the
// terminal move the cursor or set its title. Newlines and tabs stay.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// newFetcher builds the feed fetcher from the built-in list or a JSON file.
func newFetcher(path string) (*feeds.Fetcher, error) {
	cfg := feeds.Default()
	if path != "" {
		c, err := feeds.Load(path)
		if err != nil {
			return nil, err
		}
		cfg = c
	}
	var known []string
	for _, s := range mock.Sources {
		known = append(known, strings.TrimPrefix(s.Name, "scout-"))
	}
	if err := cfg.Validate(known); err != nil {
		return nil, err
	}
	return feeds.NewFetcher(cfg, feeds.Options{})
}

// runCheckFeeds downloads every feed once and says what came back. The exit
// code is 0 if every source has at least one working feed, 1 otherwise.
func runCheckFeeds(f *feeds.Fetcher) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	cfg := f.Config()
	fmt.Printf("Checking feeds (items newer than %d days count as fresh). Nothing is saved.\n\n", cfg.MaxAgeDays)
	bad := 0
	for _, s := range mock.Sources {
		name := strings.TrimPrefix(s.Name, "scout-")
		sc := cfg.Sources[name]
		fmt.Printf("%s\n", name)
		working := 0
		for _, u := range sc.Feeds {
			t0 := time.Now()
			items, err := f.FetchFeed(ctx, u)
			if err != nil {
				fmt.Printf("  FAIL  %v\n        %s\n", err, u)
				continue
			}
			fresh, newest := 0, time.Time{}
			for _, it := range items {
				if it.Published.After(newest) {
					newest = it.Published
				}
				if !it.Published.IsZero() && time.Since(it.Published) < time.Duration(cfg.MaxAgeDays)*24*time.Hour {
					fresh++
				}
			}
			age := "no dates"
			if !newest.IsZero() {
				age = "newest " + time.Since(newest).Round(time.Hour).String() + " ago"
			}
			state := "ok   "
			if fresh == 0 {
				state = "STALE"
			} else {
				working++
			}
			fmt.Printf("  %s %2d items, %2d fresh, %s, %.1fs\n        %s\n", state, len(items), fresh, age, time.Since(t0).Seconds(), u)
		}
		if working == 0 {
			bad++
			fmt.Println("  -> this source would report no news")
		}
		fmt.Println()
	}
	if bad > 0 {
		fmt.Printf("%d of %d sources have no working feed. Edit the list (--feeds file.json) or fix your network.\n", bad, len(mock.Sources))
		return 1
	}
	fmt.Println("Every source has at least one working feed.")
	return 0
}
