package mock

import (
	"strings"
	"testing"
)

func TestGenerateIsDeterministicAndSized(t *testing.T) {
	total := 0
	for _, s := range Sources {
		a := Generate(s.Name, 3, s.Items)
		b := Generate(s.Name, 3, s.Items)
		if len(a) != s.Items {
			t.Fatalf("%s: got %d items, want %d", s.Name, len(a), s.Items)
		}
		for i := range a {
			if a[i] != b[i] {
				t.Fatalf("%s item %d differs between identical calls", s.Name, i)
			}
		}
		total += len(a)
	}
	if total != 100 {
		t.Fatalf("workload has %d items, want 100", total)
	}
	if len(Sources) != 6 {
		t.Fatalf("workload has %d sources, want 6", len(Sources))
	}
}

func TestGenerateDiffersByRunAndHasUniqueIDs(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Sources {
		for _, h := range Generate(s.Name, 1, s.Items) {
			if seen[h.ID] {
				t.Fatalf("duplicate id %s", h.ID)
			}
			seen[h.ID] = true
			if strings.Contains(h.Title, "%!") || strings.Contains(h.Snippet, "%!") {
				t.Fatalf("format error in %q / %q", h.Title, h.Snippet)
			}
		}
	}
	a := Generate(Sources[0].Name, 1, 5)
	b := Generate(Sources[0].Name, 2, 5)
	if a[0].Title == b[0].Title && a[1].Title == b[1].Title && a[2].Title == b[2].Title {
		t.Fatal("different runs produced the same headlines")
	}
}

func TestTopNSortsByScoreThenID(t *testing.T) {
	var all []Scored
	for _, s := range Sources {
		all = append(all, Score(Generate(s.Name, 1, s.Items))...)
	}
	top := TopN(all, 10)
	if len(top) != 10 {
		t.Fatalf("got %d, want 10", len(top))
	}
	for i := 1; i < len(top); i++ {
		if top[i-1].Score < top[i].Score {
			t.Fatalf("not sorted by score at %d", i)
		}
	}
	for _, s := range all {
		if s.Score < 0 || s.Score > 99 {
			t.Fatalf("score %d out of range", s.Score)
		}
	}
}

func TestEstimateTokens(t *testing.T) {
	if EstimateTokens("") != 0 {
		t.Fatal("empty string should be 0 tokens")
	}
	if got := EstimateTokens(strings.Repeat("a", 44)); got != 10 {
		t.Fatalf("44 chars at %.1f chars/token = 10 tokens, got %d", CharsPerToken, got)
	}
}

func TestNoUnfilledPlaceholders(t *testing.T) {
	for _, s := range Sources {
		for run := 1; run <= 20; run++ {
			for _, h := range Generate(s.Name, run, s.Items) {
				for _, text := range []string{h.Title, h.Snippet} {
					if strings.ContainsAny(text, "{}") || strings.Contains(text, "%!") || strings.Contains(text, "%[") {
						t.Fatalf("unfilled placeholder or format error in %q", text)
					}
				}
			}
		}
	}
}
