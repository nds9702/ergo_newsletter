package newsroom

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nds9702/ergo_newsletter/internal/mock"
)

func batch(ids ...string) []mock.Headline {
	var out []mock.Headline
	for _, id := range ids {
		out = append(out, mock.Headline{ID: id, Source: "s", Title: "t " + id})
	}
	return out
}

func TestParseScoresJSONLines(t *testing.T) {
	text := "{\"id\":\"a\",\"score\":88,\"why\":\"direct\"}\n{\"id\":\"b\",\"score\":12.6,\"why\":\"meh\"}\n"
	got, dropped := parseScores(text, batch("a", "b"))
	if len(got) != 2 || dropped != 0 || got[0].Score != 88 || got[1].Score != 13 || got[0].Why != "direct" {
		t.Fatalf("got %+v dropped %d", got, dropped)
	}
}

func TestParseScoresToleratesFencesProseAndArrays(t *testing.T) {
	fenced := "Here are the scores:\n```json\n{\"id\":\"a\",\"score\":70,\"why\":\"x\"}\n{\"id\":\"b\",\"score\":60,\"why\":\"y\"}\n```\nDone."
	if got, _ := parseScores(fenced, batch("a", "b")); len(got) != 2 {
		t.Fatalf("fenced: %+v", got)
	}
	arr := "[{\"id\":\"a\",\"score\":70,\"why\":\"x\"},{\"id\":\"b\",\"score\":60,\"why\":\"y\"}]"
	if got, _ := parseScores(arr, batch("a", "b")); len(got) != 2 {
		t.Fatalf("array: %+v", got)
	}
}

func TestParseScoresDropsBadLines(t *testing.T) {
	text := `{"id":"a","score":999,"why":"clamped"}
{"id":"a","score":1,"why":"duplicate"}
{"id":"zzz","score":50,"why":"unknown id"}
{"id":"b","score":"high","why":"not a number"}
not json at all
{"id":"c","score":-5,"why":"negative"}`
	got, dropped := parseScores(text, batch("a", "b", "c"))
	if len(got) != 2 || dropped != 1 {
		t.Fatalf("got %+v dropped %d, want 2 scored and 1 dropped", got, dropped)
	}
	if got[0].Score != 100 || got[1].Score != 0 {
		t.Fatalf("scores must be clamped to 0..100: %+v", got)
	}
}

func TestParseScoresEmptyAndLongWhy(t *testing.T) {
	if got, dropped := parseScores("", batch("a")); len(got) != 0 || dropped != 1 {
		t.Fatalf("empty reply: %+v %d", got, dropped)
	}
	long := fmt.Sprintf(`{"id":"a","score":5,"why":%q}`, strings.Repeat("x", 400))
	got, _ := parseScores(long, batch("a"))
	if len(got) != 1 || len([]rune(got[0].Why)) > 160 {
		t.Fatalf("why not truncated: %d characters", len([]rune(got[0].Why)))
	}
}

func TestClipNeverSplitsWordsOrCharacters(t *testing.T) {
	long := "OSS/BSS modernisation directly affects IT transformation, billing agility and customer experience; pilot scope needs scrutiny before anyone commits budget to it"
	got := clip(long, 100)
	if len([]rune(got)) > 100 {
		t.Fatalf("too long: %d", len([]rune(got)))
	}
	if !strings.HasSuffix(got, "…") || strings.HasSuffix(got, "scr…") {
		t.Fatalf("must cut at a word boundary and mark the cut: %q", got)
	}
	if strings.Contains(strings.TrimSuffix(got, "…"), "  ") {
		t.Fatalf("stray spaces: %q", got)
	}
	if clip("short", 100) != "short" {
		t.Fatal("short text must be unchanged")
	}
	multi := strings.Repeat("ü", 300)
	if g := clip(multi, 50); len([]rune(g)) > 50 || strings.ContainsRune(g, '\uFFFD') {
		t.Fatalf("multi-byte text was split: %q", g)
	}
}
