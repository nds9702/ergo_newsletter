package bench

import "testing"

func fakeCounts(p Plan) Counts {
	c := Counts{}
	for id, text := range p.Texts {
		c[id] = Count{Ergo: len(text) / 4, Words: len(text) / 6, Chars: len(text)}
	}
	return c
}

func TestPlanShape(t *testing.T) {
	p := BuildPlan(1)
	if p.Items != 100 {
		t.Fatalf("items = %d, want 100", p.Items)
	}
	swarm, mono := 0, 0
	for _, c := range p.Calls {
		switch c.Arch {
		case "swarm":
			swarm++
		case "monolith":
			mono++
		}
		for _, id := range append(append([]string{}, c.In...), c.Out...) {
			if _, ok := p.Texts[id]; !ok {
				t.Fatalf("call %q refers to missing text %q", c.Name, id)
			}
		}
	}
	if swarm != 7 || mono != 1 {
		t.Fatalf("calls: swarm %d monolith %d, want 7 and 1", swarm, mono)
	}
}

func TestTalliesAndPricing(t *testing.T) {
	p := BuildPlan(1)
	c := fakeCounts(p)
	tl, err := Tallies(p, c)
	if err != nil {
		t.Fatal(err)
	}
	rs := Results(tl)
	if len(rs) != 4 {
		t.Fatalf("results = %d, want 4", len(rs))
	}
	sE := Pick(rs, "swarm", Ergo.Name)
	if !sE.Exact || sE.CostLo != sE.Cost || sE.CostHi != sE.Cost {
		t.Fatalf("Ergo-1.0 row must be exact: %+v", sE)
	}
	sO := Pick(rs, "swarm", Opus.Name)
	if sO.Exact || !(sO.CostLo <= sO.Cost && sO.Cost <= sO.CostHi) {
		t.Fatalf("Opus central value must lie inside its range: %+v", sO)
	}
	want := float64(tl["swarm"].ErgoIn)/1e6*Ergo.InPerM + float64(tl["swarm"].ErgoOut)/1e6*Ergo.OutPerM
	if sE.Cost != want {
		t.Fatalf("swarm Ergo cost = %v, want %v", sE.Cost, want)
	}
}

func TestMissingCountIsAnError(t *testing.T) {
	p := BuildPlan(1)
	c := fakeCounts(p)
	delete(c, "sys.analyst")
	if _, err := Tallies(p, c); err == nil {
		t.Fatal("expected an error for a missing count")
	}
}
