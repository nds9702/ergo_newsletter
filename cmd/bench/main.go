// Command bench is the offline token benchmark: swarm vs one big prompt,
// priced on Amazon Ergo-1.0 and Claude Opus 5.5. It makes no API calls.
//
//	go run ./cmd/bench export  -o bench/plan.json
//	python3 -I tools/count_tokens.py third_party/ergo-tokenizer/tokenizer.json bench/plan.json bench/counts.json
//	go run ./cmd/bench report  -plan bench/plan.json -counts bench/counts.json -o docs/BENCHMARK.md
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/nds9702/ergo_newsletter/internal/bench"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "export":
		fs := flag.NewFlagSet("export", flag.ExitOnError)
		out := fs.String("o", "bench/plan.json", "where to write the plan")
		run := fs.Int("run", 1, "run number (changes which mock headlines are generated)")
		_ = fs.Parse(os.Args[2:])
		p := bench.BuildPlan(*run)
		must(writeJSON(*out, p))
		fmt.Printf("plan written to %s: %d texts, %d calls, %d items\n", *out, len(p.Texts), len(p.Calls), p.Items)
	case "report":
		fs := flag.NewFlagSet("report", flag.ExitOnError)
		planPath := fs.String("plan", "bench/plan.json", "plan from the export step")
		countsPath := fs.String("counts", "bench/counts.json", "counts from tools/count_tokens.py")
		out := fs.String("o", "docs/BENCHMARK.md", "report file (use - for stdout)")
		note := fs.String("tokenizer-note", "Counted with the tokenizer.json published in the Amazon-FMR/Ergo Hugging Face repository, without special tokens.", "sentence describing the tokenizer used")
		_ = fs.Parse(os.Args[2:])
		var p bench.Plan
		var c bench.Counts
		must(readJSON(*planPath, &p))
		must(readJSON(*countsPath, &c))
		t, err := bench.Tallies(p, c)
		must(err)
		md := bench.Markdown(p, c, t, bench.Results(t), *note)
		if *out == "-" {
			fmt.Print(md)
			return
		}
		must(os.WriteFile(*out, []byte(md), 0o644))
		fmt.Println("report written to", *out)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: bench export [-o plan.json] | bench report [-plan plan.json] [-counts counts.json] [-o report.md]")
	os.Exit(2)
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
