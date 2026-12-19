package newsroom

import (
	"encoding/json"
	"strings"

	"github.com/nds9702/ergo_newsletter/internal/mock"
)

type scoreLine struct {
	ID    string  `json:"id"`
	Score float64 `json:"score"`
	Why   string  `json:"why"`
}

// parseScores reads an analyst's reply: one JSON object per line, as the
// prompt asks. It is deliberately forgiving about what models wrap around
// that (code fences, a lead-in sentence, a JSON array) and strict about the
// content: unknown ids, duplicates and non-numeric scores are dropped, and
// scores are clamped to 0..100. dropped counts batch items with no usable score.
func parseScores(text string, batch []mock.Headline) (scored []mock.Scored, dropped int) {
	byID := make(map[string]mock.Headline, len(batch))
	for _, h := range batch {
		byID[h.ID] = h
	}
	seen := map[string]bool{}
	add := func(l scoreLine) {
		h, ok := byID[l.ID]
		if !ok || seen[l.ID] {
			return
		}
		seen[l.ID] = true
		sc := int(l.Score + 0.5)
		if sc < 0 {
			sc = 0
		}
		if sc > 100 {
			sc = 100
		}
		why := clip(strings.TrimSpace(l.Why), 160)
		scored = append(scored, mock.Scored{Headline: h, Score: sc, Why: why})
	}

	t := strings.TrimSpace(text)
	var arr []scoreLine
	if i, j := strings.Index(t, "["), strings.LastIndex(t, "]"); i >= 0 && j > i && json.Unmarshal([]byte(t[i:j+1]), &arr) == nil {
		for _, l := range arr {
			add(l)
		}
	} else {
		for _, line := range strings.Split(t, "\n") {
			i, j := strings.Index(line, "{"), strings.LastIndex(line, "}")
			if i < 0 || j <= i {
				continue
			}
			var l scoreLine
			if json.Unmarshal([]byte(line[i:j+1]), &l) == nil {
				add(l)
			}
		}
	}
	return scored, len(batch) - len(scored)
}

// clip shortens s to at most n characters, cutting at a word boundary and
// marking the cut with an ellipsis. It counts runes, so it never splits a
// multi-byte character.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := r[:n-1]
	if i := lastSpace(cut); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(string(cut), " ,;:.") + "…"
}

func lastSpace(r []rune) int {
	for i := len(r) - 1; i >= 0; i-- {
		if r[i] == ' ' {
			return i
		}
	}
	return -1
}
