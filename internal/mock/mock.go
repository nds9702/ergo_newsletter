// Package mock generates synthetic news and a synthetic model, so the whole
// Newsroom can run without network access or an AWS key.
//
// All company names are fictional on purpose: mock headlines must never read
// like real news about real firms.
package mock

import (
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"sort"
	"strings"

	"github.com/nds9702/ergo_newsletter/internal/events"
	"github.com/nds9702/ergo_newsletter/internal/prompts"
)

// CharsPerToken is the planning ratio the mock model uses when it has no real
// tokenizer. The benchmark replaces it with exact Ergo-1.0 counts.
const CharsPerToken = 4.4

func EstimateTokens(s string) int {
	if s == "" {
		return 0
	}
	return int(math.Ceil(float64(len(s)) / CharsPerToken))
}

type Headline struct {
	ID      string
	Source  string
	Title   string
	Snippet string
	Link    string // empty for fictional headlines
}

type Scored struct {
	Headline
	Score int
	Why   string
}

type Source struct {
	Name  string
	Items int
}

// Sources: 6 sources, 100 items per run (the "medium" benchmark workload).
var Sources = []Source{
	{"scout-eu-telco", 17},
	{"scout-ai-vendors", 17},
	{"scout-swiss-market", 17},
	{"scout-5g-network", 17},
	{"scout-enterprise-it", 16},
	{"scout-regulation", 16},
}

var (
	operators = []string{"Alpenmobil", "Rhinecom", "Nordlink", "Iberotel", "Lakeline", "Danubia Telecom", "Fjordnet", "Adriacom"}
	vendors   = []string{"Vektor Networks", "Aurelia Systems", "Quantra Cloud", "Helio AI", "Brightwave Software", "Kestrel Data"}
	topics    = []string{"network slicing", "open RAN", "private 5G", "fixed wireless access", "edge cloud", "OSS and BSS modernisation", "AI contact centres", "data sovereignty"}
)

type template struct {
	title   string
	snippet string
}

var templates = map[string][]template{
	"scout-eu-telco": {
		{"{op1} signs {n}-year network sharing deal with {op2}", "The agreement covers rural coverage and is expected to cut annual capex by {pct}%. Both operators say the deal keeps spectrum and customer relationships separate."},
		{"{op1} reports {pct}% rise in fixed wireless subscribers", "Growth came mainly from small businesses. The operator plans to extend the service to {n} more regions this year."},
		{"{op1} opens consultation on a merger with {op2}", "The move would create the third largest operator in the region. Analysts point to integration of IT platforms as the main risk."},
		{"{op1} cuts {n} legacy IT systems in cost programme", "The simplification effort targets billing, order management and reporting. Savings are put at {pct}% of IT run cost."},
	},
	"scout-ai-vendors": {
		{"{vendor} launches agent platform for telecom contact centres", "The platform resolves up to {pct}% of billing queries without a human. Pricing is per resolved conversation."},
		{"{vendor} cuts inference prices by {pct}%", "The cut applies to its largest model tier and to batch workloads. Enterprise customers ask whether committed volumes still pay off."},
		{"{vendor} adds sovereign cloud region for European customers", "Data stays inside the region and operators can bring their own keys. General availability is planned within {n} weeks."},
		{"{op1} selects {vendor} as strategic AI partner", "The multi-year agreement covers network automation and customer service. Neither side disclosed financial terms."},
	},
	"scout-swiss-market": {
		{"{op1} extends 5G standalone to {n} more cantons", "The upgrade enables low-latency services for enterprise customers. Rollout is on schedule according to the operator."},
		{"{op1} and {op2} trial {topic} with a large retailer", "The pilot runs in {n} stores and measures service quality against the current network. Results are due next quarter."},
		{"Regulator reviews tariff transparency rules for mobile roaming", "Operators would have to publish effective prices per megabyte. Industry groups warn about compliance cost for older billing systems."},
		{"{op1} announces {n} new data centre sites for edge workloads", "The sites target manufacturing and logistics customers. Power supply and permits remain the main constraints."},
	},
	"scout-5g-network": {
		{"{vendor} demonstrates {topic} with {pct}% lower energy use", "The trial combined new radio units with automated sleep modes. Field results will follow later this year."},
		{"Operators push for common {topic} interfaces at standards meeting", "The proposal aims to reduce integration effort between vendors. Several large operators have signalled support."},
		{"{op2} completes {n}-site {topic} rollout ahead of plan", "The network now serves industrial parks and ports. The operator reports stable latency under load."},
		{"Study finds {pct}% of network outages trace back to change errors", "Automation and better testing are named as the most effective fixes. The study covers {n} operators."},
	},
	"scout-enterprise-it": {
		{"{vendor} warns of end of support for legacy ERP modules", "Operators running older releases face a forced migration within {n} months. The vendor offers a migration programme."},
		{"{op1} moves {n} billing workloads to public cloud", "The migration follows a two-year simplification programme. Security and data residency reviews delayed the first phase."},
		{"{vendor} releases observability suite for hybrid telecom estates", "The suite correlates network and IT signals in one view. Early users report faster incident analysis."},
		{"Survey: {pct}% of telecom CIOs rank AI governance as top priority", "Respondents also cite skills gaps and vendor lock-in. Budgets for generative AI pilots grew year on year."},
	},
	"scout-regulation": {
		{"EU guidance clarifies AI obligations for critical infrastructure operators", "Telecom operators must document risk controls for AI in network operations. Obligations phase in over {n} months."},
		{"Regulator opens consultation on {topic} and spectrum sharing", "The consultation closes in {n} weeks. Operators are asked to comment on technical and commercial terms."},
		{"New resilience rules require {n}-hour incident reporting", "Operators must report significant outages quickly and describe root causes. Penalties apply for repeated failures."},
		{"{op1} fined over data retention failures", "The regulator cites unclear retention periods in legacy platforms. The operator says remediation is under way."},
	},
}

var keywordWeights = []struct {
	word   string
	weight int
	why    string
}{
	{"AI", 18, "Direct bearing on the AI operating model"},
	{"agent", 16, "Agentic automation changes the service model"},
	{"cloud", 12, "Affects cloud and data sovereignty choices"},
	{"legacy", 14, "Touches the legacy simplification agenda"},
	{"billing", 10, "Billing platform implications"},
	{"migration", 12, "Migration risk and sequencing to plan for"},
	{"standalone", 10, "Network capability that enterprise products depend on"},
	{"open RAN", 10, "Vendor strategy and integration effort"},
	{"outage", 12, "Resilience exposure worth a review"},
	{"regulator", 11, "Compliance work to schedule"},
	{"consultation", 11, "Chance to shape the rules"},
	{"pricing", 9, "Commercial terms to renegotiate"},
	{"sovereign", 12, "Data residency and control implications"},
	{"governance", 10, "Governance gap to close"},
}

func seedFor(parts ...string) (uint64, uint64) {
	h := fnv.New64a()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	s := h.Sum64()
	return s, s ^ 0x9e3779b97f4a7c15
}

// Generate returns n deterministic headlines for a source and run.
func Generate(source string, run, n int) []Headline {
	a, b := seedFor(source, fmt.Sprint(run))
	r := rand.New(rand.NewPCG(a, b))
	tpls := templates[source]
	if len(tpls) == 0 {
		tpls = templates["scout-eu-telco"]
	}
	out := make([]Headline, 0, n)
	seen := map[string]bool{}
	for i, tries := 0, 0; i < n; tries++ {
		t := tpls[r.IntN(len(tpls))]
		op1 := operators[r.IntN(len(operators))]
		op2 := operators[r.IntN(len(operators))]
		if op2 == op1 {
			op2 = operators[(r.IntN(len(operators)-1)+1+indexOf(operators, op1))%len(operators)]
		}
		num := 2 + r.IntN(28)
		pct := 5 + r.IntN(40)
		ven := vendors[r.IntN(len(vendors))]
		top := topics[r.IntN(len(topics))]
		fill := strings.NewReplacer("{op1}", op1, "{op2}", op2, "{n}", fmt.Sprint(num), "{pct}", fmt.Sprint(pct), "{vendor}", ven, "{topic}", top)
		title := fill.Replace(t.title)
		if seen[title] && tries < 50*n { // a source never repeats a headline within one run
			continue
		}
		seen[title] = true
		out = append(out, Headline{
			ID:      fmt.Sprintf("%s-%02d-r%d", strings.TrimPrefix(source, "scout-"), i+1, run),
			Source:  strings.TrimPrefix(source, "scout-"),
			Title:   title,
			Snippet: fill.Replace(t.snippet),
		})
		i++
	}
	return out
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return 0
}

// Score is the mock model's judgement: keyword weights plus deterministic noise.
func Score(items []Headline) []Scored {
	out := make([]Scored, 0, len(items))
	for _, it := range items {
		a, b := seedFor(it.ID)
		r := rand.New(rand.NewPCG(a, b))
		text := it.Title + " " + it.Snippet
		score := 28 + r.IntN(22)
		bestW, why := 0, "General industry context"
		for _, k := range keywordWeights {
			if strings.Contains(text, k.word) {
				score += k.weight
				if k.weight > bestW {
					bestW, why = k.weight, k.why
				}
			}
		}
		if score > 99 {
			score = 99
		}
		out = append(out, Scored{Headline: it, Score: score, Why: why})
	}
	return out
}

func ToPromptItems(items []Headline) []prompts.Item {
	out := make([]prompts.Item, len(items))
	for i, it := range items {
		out[i] = prompts.Item{ID: it.ID, Source: it.Source, Title: it.Title, Snippet: it.Snippet}
	}
	return out
}

func ToScoredPromptItems(items []Scored) []prompts.ScoredItem {
	out := make([]prompts.ScoredItem, len(items))
	for i, it := range items {
		out[i] = prompts.ScoredItem{
			Item:  prompts.Item{ID: it.ID, Source: it.Source, Title: it.Title, Snippet: it.Snippet},
			Score: it.Score,
			Why:   it.Why,
		}
	}
	return out
}

// AnalystOutput renders what the analyst model would reply: one JSON line per item.
func AnalystOutput(scored []Scored) string {
	var b strings.Builder
	for i, s := range scored {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, `{"id":%q,"score":%d,"why":%q}`, s.ID, s.Score, s.Why)
	}
	return b.String()
}

// TopN sorts by score (stable on ID) and returns the best n.
func TopN(all []Scored, n int) []Scored {
	sorted := append([]Scored(nil), all...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Score != sorted[j].Score {
			return sorted[i].Score > sorted[j].Score
		}
		return sorted[i].ID < sorted[j].ID
	})
	if len(sorted) > n {
		sorted = sorted[:n]
	}
	return sorted
}

// DigestMarkdown renders what the editor model would reply.
func DigestMarkdown(run int, top []Scored, degraded bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Ergo Newsroom briefing, run %d\n\n", run)
	if degraded {
		b.WriteString("> Degraded run: some sources did not report in time.\n\n")
	}
	for i, s := range top {
		fmt.Fprintf(&b, "## %d. %s\n\n%s\n\nSo what: %s (%s, score %d)\n\n", i+1, s.Title, s.Snippet, sentence(s.Why), s.Source, s.Score)
		if s.Link != "" {
			fmt.Fprintf(&b, "Source: %s\n\n", s.Link)
		}
	}
	return b.String()
}

// sentence makes sure a note ends with sentence punctuation, without doubling it.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	switch s[len(s)-1] {
	case '.', '!', '?':
		return s
	}
	if strings.HasSuffix(s, "…") {
		return s
	}
	return s + "."
}

func ToDigestItems(top []Scored) []events.DigestItem {
	out := make([]events.DigestItem, len(top))
	for i, s := range top {
		out[i] = events.DigestItem{Rank: i + 1, Score: s.Score, Source: s.Source, Title: s.Title, Why: s.Why, Link: s.Link}
	}
	return out
}

// MonolithTokens is what one big prompt would have used for the same run.
func MonolithTokens(all []Headline, run int) (in, out int) {
	in = EstimateTokens(prompts.SystemMonolith) + EstimateTokens(prompts.ItemsBlock(ToPromptItems(all)))
	scored := Score(all)
	out = EstimateTokens(DigestMarkdown(run, TopN(scored, 10), false))
	return in, out
}
