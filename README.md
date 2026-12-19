# Ergo Newsroom

A fault-tolerant newsroom of cooperating agents, built on the [Ergo Framework](https://github.com/ergo-services/ergo) (Go actors, supervision trees, cron) and shown live in a browser or in the terminal.

Scouts collect telecom and AI news, analysts score it, an editor writes a ten item briefing. The scouts either generate fictional headlines (default) or read real public RSS and Atom feeds (`--news rss`). The model side runs in two modes:

- **Mock mode (default).** No model is called, no network is needed and no AWS key is read. The "model" is a deterministic stand-in that books the tokens a real call would use, so you can watch cost and fault tolerance before spending anything.
- **Live mode (`--live`).** The analysts and the editor call **Amazon Ergo-1.0 on Amazon Bedrock, and only that model**. No Claude model is called anywhere in the app: the model id is checked at startup and anything that is not an Amazon Ergo id is refused.

The two choices are independent: `--news rss` works with the offline mock model (nothing is spent, no key is read) and with `--live`.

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

Other flags: `--speed 3` (faster simulation, mock only), `--out briefings` (write `briefing-run-N.md` files), `--cron "0 8 * * 1-5"` (change the schedule), `--verbose` (show Ergo's own log), `--once` (run one digest, print the briefing and token totals, exit).

The dashboard has no login, so it binds to `127.0.0.1` by default. Do not expose it to a network.

## Live mode: calling Amazon Ergo-1.0

Live mode costs real money, roughly 2 US cents per digest (about 10,000 tokens at $1.00 in / $3.00 out per million). Prices are the Ergo-1.0 Standard list prices for the Global inference profile.

1. **Create a Bedrock API key** in the AWS console and note the **Region** you created it in. Short-term keys expire after 12 hours and work only in their Region.
2. **Keep the key outside this repository**, which is public. For example in `~/.config/ergoproto/env` (mode 600), containing two lines:

   ```bash
   export AWS_BEARER_TOKEN_BEDROCK='...your key...'
   export AWS_REGION=eu-central-1
   ```

3. **Load it into your shell and run one digest:**

   ```bash
   source ~/.config/ergoproto/env
   go run ./cmd/newsroom --live --once
   ```

   Or run the dashboard and press **Run digest**: `go run ./cmd/newsroom --live`. The header shows a red **LIVE** badge with the model and Region, and the token card shows the usage Bedrock billed.

Ergo-1.0 is available only through cross-Region inference profiles. The default is `global.amazon.ergo-1.0`, which works from most Regions including `eu-central-1` (Frankfurt) and `eu-central-2` (Zurich). `us.amazon.ergo-1.0` works only from `us-east-1`, `us-east-2`, `us-west-1` and `us-west-2`. Your prompts may be processed in other Regions; only news titles and short snippets are sent (fictional ones by default, or the real feed items with `--news rss`).

| Safeguard | Behaviour |
|---|---|
| Ergo-only | `--model` accepts only ids like `global.amazon.ergo-1.0`; anything naming Claude or Anthropic, or any other model, is refused |
| Key handling | Read from the environment only. Never printed, never in a flag, never in an Ergo environment, redacted from errors and from `%v` |
| Endpoint | Always `bedrock-runtime.<region>.amazonaws.com`; there is no endpoint flag, so the key cannot be sent elsewhere |
| Spending limit | `--max-cost` (default `$1.00`) stops further calls once reached; the editor then publishes a degraded briefing |
| `--demo` | Refused with `--live`, because it would run a digest every 20 seconds |
| Failures | Throttling and 5xx errors are retried with backoff. A failed analyst call loses only its batch, the editor publishes a **degraded** briefing straight away, and nothing crash-loops against a paid API |

The model calls run in Ergo meta processes, the framework's way to bridge blocking I/O into actors: each call has its own goroutine, reports back with an ordinary message, and is cancelled if its actor dies.

Live token counts are the `usage` Bedrock reports. The "one big prompt" bar remains an estimate, computed from the same runs.

Every live call also writes a `usage:` line to the log (and to the terminal with `--once`): tokens in and out as billed, prompt-cache tokens, how many characters of reasoning text the model returned, the stop reason, attempts and latency. If a bill looks different from the benchmark's estimate, that line says why. A `403` that says your AWS account is "being verified" is an account state, not a key problem; wait or write to `aws-verification@amazon.com`.

## Real news: RSS and Atom scouts

```bash
go run ./cmd/newsroom --check-feeds            # download every configured feed once and report what came back
go run ./cmd/newsroom --news rss --demo        # real news, offline mock model, no AWS key, no cost
go run ./cmd/newsroom --news rss --live --once # real news scored by Amazon Ergo-1.0 (about 2 US cents)
```

Each of the six scouts downloads the feeds listed for its source, keeps items from the last `maxAgeDays` days, removes duplicates and hands the newest ones to an analyst. The header shows a green **News: real RSS feeds** badge, and every briefing item links to its article.

**The feed list.** The built-in list is [internal/feeds/default.json](internal/feeds/default.json). To use your own, copy it, edit it and pass `--feeds my-feeds.json`. The format is strict: unknown fields are rejected.

```json
{
  "maxAgeDays": 7,
  "sources": {
    "eu-telco":      { "feeds": ["https://www.lightreading.com/rss.xml"], "max": 15 },
    "ai-vendors":    { "feeds": ["https://huggingface.co/blog/feed.xml"] },
    "swiss-market":  { "feeds": ["https://www.nzz.ch/technologie.rss"] },
    "5g-network":    { "feeds": ["https://www.rcrwireless.com/feed"] },
    "enterprise-it": { "feeds": ["https://www.theregister.com/headlines.atom"] },
    "regulation":    { "feeds": ["https://edpb.europa.eu/feed/news_en"] }
  }
}
```

Every one of the six sources must be present, with 1 to 8 `http`/`https` feeds each and no credentials in the URL. Feeds go stale or start refusing automated clients (several publishers answer `403` or `404`); run `--check-feeds` after editing the list, and again from time to time. A source whose feeds all fail loses its batch: the editor publishes a degraded briefing from the other sources straight away and the failure is logged with its reason.

**Feed text is untrusted.** A feed is written by someone else, and its text ends up in a model prompt and on your screen. The Newsroom treats it as data:

| Risk | Defence |
|---|---|
| Prompt injection in a title or snippet | Markup, control, bidirectional and zero-width characters are removed, newlines are collapsed so an item cannot forge another item's line, and `<` and `>` are dropped. Items are sent between `<items>` and `</items>` under a system prompt that says they are untrusted text to be read as data. This reduces the risk; it cannot remove it. A model can still be swayed by persuasive text, so treat the briefing as a draft |
| The model repeating an injection | The analyst's note, which re-enters the editor's prompt, gets the same cleaning |
| A feed pointing at your own network (SSRF) | Connections to loopback, private, link-local, carrier-grade NAT and multicast addresses are refused at connection time, so redirects and DNS tricks cannot get around it |
| Huge or slow feeds | 15 second timeout, 2 MiB size limit, at most 4 redirects |
| Dangerous links | Only `http` and `https` links are kept; tracking parameters such as `utm_*` are removed. The dashboard shows titles as plain text and only turns a link into a clickable one after parsing it |
| Escape sequences in the terminal | Control characters are stripped from everything `--once` prints |

Limitations: HTTP proxies are not supported, so behind a corporate proxy the downloads fail with a clear error. The content belongs to the publishers; the Newsroom keeps only a title, a snippet of at most 300 characters and a link, and sends nothing else about you or your machine to Bedrock. Check each feed's terms before using the briefings beyond personal reading.

## How it works

```
cron (daily-digest) ──▶ coordinator ──▶ 6 scouts ──▶ 2 analysts ──▶ editor ──▶ briefing
                              │                          │             │
                              └── Amazon Ergo-1.0 (mock, or Bedrock with --live)
newsroom_sup ─┬─ ingest_sup ── scouts
              ├─ analysis_sup ─ analysts, editor
              ├─ coordinator, chaos, cron-alerts
```

| Piece | Where | Notes |
|---|---|---|
| Supervision tree, actors | `internal/newsroom` | One-for-one supervisors, `Transient` restarts, 10 restarts per 5 s |
| Cron | `internal/newsroom/app.go` | Job `daily-digest`; a failed job reaches the `cron-alerts` actor |
| No blocking | `internal/newsroom/actors.go`, `modelcall.go` | Mock latency uses `SendAfter`, never `Sleep`; live calls run in meta processes |
| Model client | `internal/llm` | Bedrock Converse over plain `net/http`; Ergo-only guard, retries, concurrency limit, spending limit |
| Telemetry | `internal/events` | A non-blocking hub; a slow dashboard drops events instead of stalling an actor |
| Browser UI | `internal/web` | Plain HTML, CSS, canvas and Server-Sent Events. No JavaScript dependencies |
| Terminal UI | `internal/tui` | [Bubble Tea](https://github.com/charmbracelet/bubbletea) and Lip Gloss |
| Mock data and model | `internal/mock`, `internal/prompts` | Fictional company names only |

The Ergo node runs with networking disabled, so it opens no ports.

## Token benchmark

[docs/BENCHMARK.md](docs/BENCHMARK.md) compares the swarm with one big prompt on Amazon Ergo-1.0 and on Claude Opus 5.5, for the same 100 items from 6 sources. It is fully offline. Headline numbers for one run:

- The swarm needs about 1.9x the tokens of one big prompt (10,998 against 5,869 on Ergo-1.0, $0.0177 against $0.0071), mostly because analysts write a score line per item. The figures use fictional headlines, with the untrusted-text rules and `<items>` delimiters of the hardened prompts included. Real feed items differ in length, so real runs will vary.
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
- **Running it with `--live`:** the Ergo Framework plus **Amazon Ergo-1.0 on Amazon Bedrock**, called by the analysts and the editor. No Claude model, in code or at runtime. The key belongs in your shell environment (`AWS_BEARER_TOKEN_BEDROCK`), never in this repository, which is public.
- **The benchmark:** compares against Claude Opus 5.5 on paper only. It makes no API calls and the app never calls that model.

## Tests

```bash
go test -race ./...
```

Includes tests that crash a real supervised agent and check its restart, throttle the model and check the degraded briefing, and check that the app's token bookkeeping matches the benchmark plan.

Live mode is tested against a fake Bedrock endpoint on localhost, so the suite never needs a key and never spends money. Those tests check the request path and headers, that only an Amazon Ergo model id is ever called, retries, the spending limit, billed-usage bookkeeping, that a key never appears in an error, and that failed model calls degrade the briefing instead of crash-looping.

RSS mode is tested against feed servers on localhost: RSS 2.0, RSS 1.0 and Atom parsing, legacy character sets, hostile text in titles and snippets (including forged item lines and attempts to close the `<items>` block, checked in the exact prompt sent to a fake Bedrock endpoint), refusal of private addresses and redirects to them, size and time limits, a failed or stale source degrading the briefing at once without restarting any agent, and cross-source duplicates. The tests never touch the internet. Use `--check-feeds` to check the real feeds.
