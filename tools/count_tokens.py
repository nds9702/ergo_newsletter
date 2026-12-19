#!/usr/bin/env python3
"""Count exact Amazon Ergo-1.0 tokens for every text in a benchmark plan.

Usage:
  python3 -I tools/count_tokens.py <tokenizer.json> <plan.json> <counts.json>

Needs the Hugging Face `tokenizers` package (pip install tokenizers) and the
Ergo-1.0 tokenizer.json from huggingface.co/Amazon-FMR/Ergo. Makes no network
calls. Words are whitespace-separated; chars are Unicode code points.
"""
import json
import sys

from tokenizers import Tokenizer


def main() -> int:
    if len(sys.argv) != 4:
        print(__doc__, file=sys.stderr)
        return 2
    tok_path, plan_path, out_path = sys.argv[1:]
    tok = Tokenizer.from_file(tok_path).compile()
    with open(plan_path, encoding="utf-8") as f:
        plan = json.load(f)
    counts = {}
    for tid, text in plan["texts"].items():
        enc = tok.encode(text, add_special_tokens=False)
        counts[tid] = {"ergo": len(enc.ids), "words": len(text.split()), "chars": len(text)}
    with open(out_path, "w", encoding="utf-8") as f:
        json.dump(counts, f, indent=2, sort_keys=True)
    total = sum(c["ergo"] for c in counts.values())
    print(f"counted {len(counts)} texts, {total} Ergo-1.0 tokens in total -> {out_path}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
