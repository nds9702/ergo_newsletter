# Ergo Newsroom

A fault-tolerant newsroom of cooperating agents, built on the [Ergo Framework](https://github.com/ergo-services/ergo) (Go actors, supervision trees, cron) and shown live in a browser or in the terminal.

**This is mock mode.** Scouts invent fictional telecom and AI headlines, analysts score them, an editor writes a ten item briefing. No model is called, no network is needed and no AWS key is read. The "model" is a deterministic stand-in that books the tokens a real call would use, so you can watch cost and fault tolerance before spending anything.

## Run it

Needs Go 1.27 or newer.

```bash
go run ./cmd/newsroom --demo            # browser dashboard at http://127.0.0.1:8080
go run ./cmd/newsroom --mode tui --demo # terminal dashboard (needs a real terminal)
go run ./cmd/newsroom --mode both       # both at once
```

`--demo` runs a digest every 20 seconds and crashes a random agent every 45 seconds. Without it, press the buttons (or `r`, `c`, `t` in the terminal):

| Control | What it does |
|---|---|
| Run digest | Starts a run now, as the daily cron job would at 06:30 Zurich time |
| Crash a random agent | The `chaos` actor kills one agent; its supervisor restarts it (visible as a green ripple) |
| Throttle model (429) | The next model call of each analyst fails with a simulated `ThrottlingException`; the analysts crash and restart, and the editor publishes a *degraded* briefing at its deadline instead of hanging |

Other flags: `--speed 3` (faster simulation), `--out briefings` (write `briefing-run-N.md` files), `--cron "0 8 * * 1-5"` (change the schedule), `--verbose` (show Ergo's own log).

The dashboard has no login, so it binds to `127.0.0.1` by default. Do not expose it to a network.

## How it works

```
cron (daily-digest) ──▶ coordinator ──▶ 6 scouts ──▶ 2 analysts ──▶ editor ──▶ briefing
                              │                          │             │
                              └───────── Amazon Ergo-1.0 (mock) ◀─────┘
newsroom_sup ─┬─ ingest_sup ── scouts
              ├─ analysis_sup ─ analysts, editor
              ├─ coordinator, chaos, cron-alerts
```

| Piece | Where | Notes |
|---|---|---|
| Supervision tree, actors | `internal/newsroom` | One-for-one supervisors, `Transient` restarts, 10 restarts per 5 s |
| Cron | `internal/newsroom/app.go` | Job `daily-digest`; a failed job reaches the `cron-alerts` actor |
| No blocking | `internal/newsroom/actors.go` | Network and model latency are simulated with `SendAfter`, never `Sleep` |
| Telemetry | `internal/events` | A non-blocking hub; a slow dashboard drops events instead of stalling an actor |
| Browser UI | `internal/web` | Plain HTML, CSS, canvas and Server-Sent Events. No JavaScript dependencies |
| Terminal UI | `internal/tui` | [Bubble Tea](https://github.com/charmbracelet/bubbletea) and Lip Gloss |
| Mock data and model | `internal/mock`, `internal/prompts` | Fictional company names only |

The Ergo node runs with networking disabled, so it opens no ports.

## Token benchmark

[docs/BENCHMARK.md](docs/BENCHMARK.md) compares the swarm with one big prompt on Amazon Ergo-1.0 and on Claude Opus 5.5, for the same 100 items from 6 sources. It is fully offline. Headline numbers for one run:

- The swarm needs about 1.8x the tokens of one big prompt, mostly because analysts write a score line per item.
- Ergo-1.0 token counts are exact (its own tokenizer). Claude Opus 5.5 counts cannot be measured offline, so the report shows a range and says how it was built.

To reproduce it you need the Ergo-1.0 tokenizer (`tokenizer.json`, about 34 MB, from the `Amazon-FMR/Ergo` repository on Hugging Face) in `third_party/ergo-tokenizer/`, which git ignores, and the Python `tokenizers` package:

```bash
go run ./cmd/bench export -o bench/plan.json
python3 -I tools/count_tokens.py third_party/ergo-tokenizer/tokenizer.json bench/plan.json bench/counts.json
go run ./cmd/bench report -o docs/BENCHMARK.md
```

`bench/plan.json` and `bench/counts.json` are committed, so `go run ./cmd/bench report` works without the tokenizer.

## Which models are involved

- **Building this repository:** written by Claude Sonnet 5.5 inside Claude Code. Not by Amazon Ergo-1.0 and not by Ergo Framework, which is a library.
- **Running it in mock mode:** the Ergo Framework only. No model of any kind.
- **Running it for real (not built yet):** the analysts and the editor would call Amazon Ergo-1.0 on Bedrock. The key belongs in your shell environment (`AWS_BEARER_TOKEN_BEDROCK`), never in this repository, which is public.

## Tests

```bash
go test -race ./...
```

Includes tests that crash a real supervised agent and check its restart, throttle the model and check the degraded briefing, and check that the app's token bookkeeping matches the benchmark plan.
