// Package bench is the offline token benchmark. It builds the exact prompts the
// Newsroom would send for one run, in two architectures, and prices them on two
// models. It makes no API calls.
//
//   - swarm:    6 analyst calls (one per source) plus 1 editor call, as built
//     in internal/newsroom.
//   - monolith: a single prompt holding all items and asking for the briefing.
//
// Token counts come from one of two sources: exact counts from the Amazon
// Ergo-1.0 tokenizer (computed by tools/count_tokens.py), or a stated
// characters-per-token ratio when no counts file is supplied.
package bench

import (
	"fmt"
	"strings"

	"github.com/nds9702/ergo_newsletter/internal/mock"
	"github.com/nds9702/ergo_newsletter/internal/prompts"
)

type Call struct {
	Arch string   `json:"arch"` // "swarm" or "monolith"
	Name string   `json:"name"`
	In   []string `json:"in"`  // text ids concatenated into the request
	Out  []string `json:"out"` // text ids concatenated into the response
}

type Plan struct {
	Run   int               `json:"run"`
	Items int               `json:"items"`
	Texts map[string]string `json:"texts"`
	Calls []Call            `json:"calls"`
}

// BuildPlan assembles every prompt and every (synthetic) response for one run
// of the medium workload: 100 items from 6 sources, a ten item briefing.
func BuildPlan(run int) Plan {
	p := Plan{Run: run, Texts: map[string]string{}}
	p.Texts["sys.analyst"] = prompts.SystemAnalyst
	p.Texts["sys.editor"] = prompts.SystemEditor
	p.Texts["sys.monolith"] = prompts.SystemMonolith

	var all []mock.Headline
	var scoredAll []mock.Scored
	for _, s := range mock.Sources {
		items := mock.Generate(s.Name, run, s.Items)
		all = append(all, items...)
		scored := mock.Score(items)
		scoredAll = append(scoredAll, scored...)
		in, out := "items."+s.Name, "out."+s.Name
		p.Texts[in] = prompts.ItemsBlock(mock.ToPromptItems(items))
		p.Texts[out] = mock.AnalystOutput(scored)
		p.Calls = append(p.Calls, Call{Arch: "swarm", Name: "analyst: " + s.Name, In: []string{"sys.analyst", in}, Out: []string{out}})
	}
	p.Items = len(all)

	top10 := mock.TopN(scoredAll, 10)
	cand := mock.TopN(scoredAll, 20)
	candItems := make([]mock.Headline, len(cand))
	for i, c := range cand {
		candItems[i] = c.Headline
	}
	p.Texts["items.editor"] = prompts.ItemsBlock(mock.ToPromptItems(candItems))
	p.Texts["out.digest"] = mock.DigestMarkdown(run, top10, false)
	p.Calls = append(p.Calls, Call{Arch: "swarm", Name: "editor: top 20 to briefing", In: []string{"sys.editor", "items.editor"}, Out: []string{"out.digest"}})

	p.Texts["items.all"] = prompts.ItemsBlock(mock.ToPromptItems(all))
	p.Calls = append(p.Calls, Call{Arch: "monolith", Name: "one prompt: 100 items to briefing", In: []string{"sys.monolith", "items.all"}, Out: []string{"out.digest"}})
	return p
}

// Count is what the tokenizer script reports for one text.
type Count struct {
	Ergo  int `json:"ergo"` // exact Amazon Ergo-1.0 tokens
	Words int `json:"words"`
	Chars int `json:"chars"`
}

type Counts map[string]Count

// Model describes a price list and how its tokens are obtained.
type Model struct {
	Name     string
	ID       string
	InPerM   float64
	OutPerM  float64
	Source   string
	Estimate string // how tokens are derived
}

var (
	Ergo = Model{Name: "Amazon Ergo-1.0", ID: "global.amazon.ergo-1.0", InPerM: 1.00, OutPerM: 3.00,
		Source: "Amazon Bedrock model card, Global cross-Region inference, Standard tier", Estimate: "exact (Ergo-1.0 tokenizer)"}
	Opus = Model{Name: "Claude Opus 5.5", ID: "claude-opus-5-5", InPerM: 4.00, OutPerM: 20.00,
		Source: "Claude API docs, model overview for Claude Opus 5.5", Estimate: "estimated, range of three methods"}
)

// Claude token estimation. No Claude tokenizer is used offline, so three
// proxies bracket the answer. The two ratios come from the Claude docs, which
// say 1M tokens is roughly 555k words or 2.5M characters on the current
// tokenizer (Opus 4.7 and later, which includes Opus 5.5). Both ratios describe
// English prose; this workload is dense with identifiers and JSON, so they
// disagree with each other, and that disagreement is the uncertainty shown.
const (
	WordsPerToken = 0.555
	CharsPerToken = 2.5
)

// Tally is the token and text-size total for a set of calls.
type Tally struct {
	Calls             int
	ErgoIn, ErgoOut   int
	WordsIn, WordsOut int
	CharsIn, CharsOut int
}

func sum(ids []string, c Counts) (tok, words, chars int, err error) {
	for _, id := range ids {
		v, ok := c[id]
		if !ok {
			return 0, 0, 0, fmt.Errorf("no count for %q", id)
		}
		tok += v.Ergo
		words += v.Words
		chars += v.Chars
	}
	return
}

// Tallies returns one Tally per architecture.
func Tallies(p Plan, c Counts) (map[string]Tally, error) {
	out := map[string]Tally{}
	for _, call := range p.Calls {
		t := out[call.Arch]
		in, win, cin, err := sum(call.In, c)
		if err != nil {
			return nil, err
		}
		o, wout, cout, err := sum(call.Out, c)
		if err != nil {
			return nil, err
		}
		t.Calls++
		t.ErgoIn += in
		t.ErgoOut += o
		t.WordsIn += win
		t.WordsOut += wout
		t.CharsIn += cin
		t.CharsOut += cout
		out[call.Arch] = t
	}
	return out, nil
}

func ceil(f float64) int { return int(f + 0.999999) }

func cost(in, out int, m Model) float64 {
	return float64(in)/1e6*m.InPerM + float64(out)/1e6*m.OutPerM
}

// Method names the three Claude token proxies.
type Method string

const (
	ByErgo  Method = "ergo-count"
	ByWords Method = "words"
	ByChars Method = "chars"
)

var Methods = []Method{ByErgo, ByWords, ByChars}

// ClaudeTokens estimates Claude tokens for a tally with one method.
func ClaudeTokens(x Tally, m Method) (in, out int) {
	switch m {
	case ByWords:
		return ceil(float64(x.WordsIn) / WordsPerToken), ceil(float64(x.WordsOut) / WordsPerToken)
	case ByChars:
		return ceil(float64(x.CharsIn) / CharsPerToken), ceil(float64(x.CharsOut) / CharsPerToken)
	default:
		return x.ErgoIn, x.ErgoOut
	}
}

// Result is one row of the final table. Lo and Hi are the extremes over the
// three Claude methods; for Ergo-1.0 they equal the exact value.
type Result struct {
	Arch, Model    string
	Calls          int
	In, Out        int // central: exact for Ergo-1.0; Ergo token count as proxy for Claude
	InLo, OutLo    int
	InHi, OutHi    int
	Cost           float64
	CostLo, CostHi float64
	Exact          bool
}

func priceRange(x Tally, m Model) (r Result) {
	first := true
	for _, meth := range Methods {
		in, out := ClaudeTokens(x, meth)
		c := cost(in, out, m)
		if meth == ByErgo {
			r.In, r.Out, r.Cost = in, out, c
		}
		if first || c < r.CostLo {
			r.CostLo, r.InLo, r.OutLo = c, in, out
		}
		if first || c > r.CostHi {
			r.CostHi, r.InHi, r.OutHi = c, in, out
		}
		first = false
	}
	return r
}

// Results prices both architectures on both models.
func Results(t map[string]Tally) []Result {
	var rs []Result
	for _, arch := range []string{"swarm", "monolith"} {
		x := t[arch]
		e := Result{Arch: arch, Model: Ergo.Name, Calls: x.Calls, In: x.ErgoIn, Out: x.ErgoOut, Exact: true}
		e.InLo, e.OutLo, e.InHi, e.OutHi = x.ErgoIn, x.ErgoOut, x.ErgoIn, x.ErgoOut
		e.Cost = cost(e.In, e.Out, Ergo)
		e.CostLo, e.CostHi = e.Cost, e.Cost
		o := priceRange(x, Opus)
		o.Arch, o.Model, o.Calls = arch, Opus.Name, x.Calls
		rs = append(rs, e, o)
	}
	return rs
}

// Pick finds a result.
func Pick(rs []Result, arch, model string) Result {
	for _, r := range rs {
		if r.Arch == arch && r.Model == model {
			return r
		}
	}
	return Result{}
}

func usd(v float64) string {
	switch {
	case v >= 100:
		return fmt.Sprintf("$%.0f", v)
	case v >= 1:
		return fmt.Sprintf("$%.2f", v)
	default:
		return fmt.Sprintf("$%.4f", v)
	}
}

func thousands(n int) string {
	s := fmt.Sprint(n)
	var b strings.Builder
	for i, ch := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(ch)
	}
	return b.String()
}

// ratioRange returns the min and max of cost(a)/cost(b) on one model over the
// three Claude token methods, using the same method for both sides.
func ratioRange(a, b Tally, m Model) (lo, hi float64) {
	first := true
	for _, meth := range Methods {
		ai, ao := ClaudeTokens(a, meth)
		bi, bo := ClaudeTokens(b, meth)
		r := cost(ai, ao, m) / cost(bi, bo, m)
		if first || r < lo {
			lo = r
		}
		if first || r > hi {
			hi = r
		}
		first = false
	}
	return
}

func textTokens(c Counts, prefix string) (n int) {
	for id, v := range c {
		if strings.HasPrefix(id, prefix) {
			n += v.Ergo
		}
	}
	return
}

// Markdown renders the full report.
func Markdown(p Plan, c Counts, t map[string]Tally, rs []Result, tokenizerNote string) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }

	sE, mE := Pick(rs, "swarm", Ergo.Name), Pick(rs, "monolith", Ergo.Name)
	sO, mO := Pick(rs, "swarm", Opus.Name), Pick(rs, "monolith", Opus.Name)
	S, M := t["swarm"], t["monolith"]

	w("# Ergo Newsroom: token benchmark")
	w("")
	w("Generated by `go run ./cmd/bench report`. Offline: **no model was called**, no AWS key was used, and nothing here was measured on a live endpoint.")
	w("")
	w("## What is compared")
	w("")
	w("One daily run of the **medium workload**: %d headlines from %d sources, scored for relevance to a senior technology leader, reduced to a ten item briefing.", p.Items, len(mock.Sources))
	w("")
	w("| Architecture | How it works | Model calls |")
	w("|---|---|---:|")
	w("| **Swarm** (what Ergo Newsroom does) | one analyst call per source (%d), then one editor call over the 20 best items | %d |", len(mock.Sources), S.Calls)
	w("| **One big prompt** | all %d items and the briefing request in a single call | %d |", p.Items, M.Calls)
	w("")
	w("Each architecture is priced on two models:")
	w("")
	w("| Model | Input / output per million tokens | Price source | Token counts |")
	w("|---|---|---|---|")
	w("| %s (`%s`) | $%.2f / $%.2f | %s | %s |", Ergo.Name, Ergo.ID, Ergo.InPerM, Ergo.OutPerM, Ergo.Source, Ergo.Estimate)
	w("| %s (`%s`) | $%.2f / $%.2f | %s | %s |", Opus.Name, Opus.ID, Opus.InPerM, Opus.OutPerM, Opus.Source, Opus.Estimate)
	w("")
	w("## Results per run")
	w("")
	w("| Architecture | Model | Calls | Input tokens | Output tokens | Cost per run | Cost range |")
	w("|---|---|---:|---:|---:|---:|---|")
	row := func(r Result, name string) {
		rng, tag := "exact", ""
		if !r.Exact {
			rng = fmt.Sprintf("%s to %s", usd(r.CostLo), usd(r.CostHi))
			tag = " (est.)"
		}
		w("| %s | %s | %d | %s%s | %s%s | %s%s | %s |", name, r.Model, r.Calls, thousands(r.In), tag, thousands(r.Out), tag, usd(r.Cost), tag, rng)
	}
	row(sE, "Swarm")
	row(mE, "One big prompt")
	row(sO, "Swarm")
	row(mO, "One big prompt")
	w("")
	w("Ergo-1.0 rows are exact token counts priced at list price. For Claude Opus 5.5 the central value assumes it tokenizes this text like Ergo-1.0 does (an assumption, not a measurement); the range spans the three methods described under Method.")
	w("")

	// where the swarm's extra tokens come from
	sysRepeat := 6*c["sys.analyst"].Ergo + c["sys.editor"].Ergo - c["sys.monolith"].Ergo
	editorReread := c["items.editor"].Ergo
	scoreOut := textTokens(c, "out.scout-")
	itemsDelta := S.ErgoIn - M.ErgoIn - sysRepeat - editorReread
	w("## Where the swarm's extra tokens come from (Ergo-1.0, exact)")
	w("")
	w("| Source of difference | Tokens | Side |")
	w("|---|---:|---|")
	w("| System prompt sent %d times instead of once | +%s | input |", S.Calls, thousands(sysRepeat))
	w("| Editor re-reads the 20 shortlisted items the analysts already read | +%s | input |", thousands(editorReread))
	w("| Analysts write one JSON score line per item | +%s | output |", thousands(scoreOut))
	w("| Item text split across calls versus one block | %+d | input |", itemsDelta)
	w("")
	w("## Findings")
	w("")
	extra := (sE.Cost - mE.Cost)
	outShare := 0.0
	if extra > 0 {
		outShare = float64(sE.Out-mE.Out) * Ergo.OutPerM / 1e6 / extra
	}
	w("1. **The swarm uses more tokens than one big prompt, not fewer.** On Ergo-1.0 it needs %s tokens against %s, a factor of %.2f (%s against %s per run). The table above shows why.",
		thousands(sE.In+sE.Out), thousands(mE.In+mE.Out), float64(sE.In+sE.Out)/float64(mE.In+mE.Out), usd(sE.Cost), usd(mE.Cost))
	w("2. **Output tokens carry most of the swarm's extra cost.** About %.0f%% of the extra Ergo-1.0 cost comes from output, because output is priced at %.0fx input and the analysts score every item. Asking each analyst for only its top few items, instead of a score per item, is the obvious lever; it is untested here.", outShare*100, Ergo.OutPerM/Ergo.InPerM)
	lo, hi := sO.CostLo/sE.Cost, sO.CostHi/sE.Cost
	mlo, mhi := ratioRange(S, M, Opus)
	w("3. **Switching model moves the cost more than switching architecture.** The swarm on Opus 5.5 costs %.1fx to %.1fx the swarm on Ergo-1.0 (exact), depending on the token estimate. The swarm costs %.2fx the monolith on Ergo-1.0 and %.2fx to %.2fx on Opus 5.5.", lo, hi, sE.Cost/mE.Cost, mlo, mhi)
	w("4. **At one run a day the absolute numbers are small.** Over 30 runs: swarm on Ergo-1.0 %s, monolith on Ergo-1.0 %s, swarm on Opus 5.5 %s to %s, monolith on Opus 5.5 %s to %s. The architecture choice is about reliability and latency here, not budget.",
		usd(sE.Cost*30), usd(mE.Cost*30), usd(sO.CostLo*30), usd(sO.CostHi*30), usd(mO.CostLo*30), usd(mO.CostHi*30))
	w("")
	w("What the extra swarm tokens buy: calls run in parallel, a failed analyst loses one source rather than the whole run, each call stays small, and Ergo supervision restarts failed agents. None of that shows in a token count.")
	w("")
	w("## Method")
	w("")
	w("- **Prompts**: built by `internal/prompts` and `internal/mock`, the same code the running app uses. A test in `internal/newsroom` checks that the app's own token bookkeeping for a full run matches this plan's call structure.")
	w("- **Responses**: synthetic, with the same shape as a real answer (a JSON line per item; a ten item markdown briefing). Real models vary in length.")
	w("- **Ergo-1.0 tokens**: exact. %s", tokenizerNote)
	w("- **Claude Opus 5.5 tokens**: not measurable offline. Three proxies are priced and the report shows the spread:")
	w("  1. *ergo-count*: assume Claude tokenizes like Ergo-1.0 (used as the central value);")
	w("  2. *words*: whitespace-separated words / %.3f, the ratio the Claude docs give for the current tokenizer (about 555k words per 1M tokens);", WordsPerToken)
	w("  3. *chars*: characters / %.1f, the docs' ratio of 2.5M characters per 1M tokens.", CharsPerToken)
	w("  Both documented ratios describe English prose. This text is mostly identifiers and JSON (%.1f characters per word against about 4.5 in prose), so the two ratios disagree and the real value could fall outside the range.", float64(S.CharsIn)/float64(S.WordsIn))
	w("- **Sizes**: swarm input %s words / %s characters; one big prompt %s words / %s characters.", thousands(S.WordsIn), thousands(S.CharsIn), thousands(M.WordsIn), thousands(M.CharsIn))
	w("")
	w("## What this does not cover")
	w("")
	w("- **Opus 5.5 adaptive thinking.** It is always on and thinking tokens are billed as output. Nothing here models them, so the Opus output side is a floor. The effort setting controls the depth.")
	w("- **Prompt caching.** Not applied. The system prompts are %d to %d tokens, below the 512 token minimum the Claude docs give for caching on Opus 5.5. I did not verify the Ergo-1.0 minimum. A longer shared prefix would change the swarm numbers.", min(c["sys.analyst"].Ergo, c["sys.editor"].Ergo, c["sys.monolith"].Ergo), max(c["sys.analyst"].Ergo, c["sys.editor"].Ergo, c["sys.monolith"].Ergo))
	w("- **Batch and Flex pricing.** The Claude Batch API takes 50%% off input and output. Bedrock lists Flex and Batch tiers for Ergo-1.0 as well. None is applied; a daily digest could run as a batch.")
	w("- **Quality.** A model that reads all %d items at once may rank differently from analysts that each see one source. This benchmark measures tokens and price only.", p.Items)
	w("- **Live behaviour.** Latency, retries on throttling and real response lengths need a live run, which this benchmark deliberately avoids.")
	w("- **Other Claude models.** Only Opus 5.5 was requested. Sonnet 5.5 is $2 / $10 and Haiku 5.5 starts at $0.10 / $0.50 per million tokens, so both would cost less than Opus.")
	return b.String()
}
