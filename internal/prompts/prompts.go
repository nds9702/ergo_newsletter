// Package prompts holds the prompt text the Newsroom sends to its model. The
// token benchmark counts these exact strings, so what is measured is what would
// be sent.
package prompts

import (
	"fmt"
	"strings"
)

const SystemAnalyst = `You are a news analyst for the Managing Director Technology of a European telecom operator.
Score each item from 0 to 100 for relevance to a senior technology leader: enterprise IT transformation, AI in the enterprise, network technology, customer experience, regulation and vendor strategy.
Prefer items with a concrete decision or action for a CIO. Penalise consumer gadgets, rumours and pure marketing.
Reply with one JSON object per line and nothing else: {"id":"<item id>","score":<0-100>,"why":"<max 15 words>"}.`

const SystemEditor = `You are the editor of a daily briefing for a senior technology executive at a European telecom operator.
You receive pre-scored news items. Write a briefing of the ten best items, ranked by relevance.
For each item write a heading with its rank, two sentences on what happened, and one sentence starting with "So what:" that names the action or decision it implies for a technology leader.
Keep the tone warm, direct and concise. Do not invent facts beyond the item text.`

const SystemMonolith = `You are the editor of a daily briefing for a senior technology executive at a European telecom operator.
Below are all of today's news items from several sources. Read all of them, silently judge relevance for a senior technology leader (enterprise IT transformation, AI in the enterprise, network technology, customer experience, regulation, vendor strategy), pick the ten best items and write a briefing.
For each item write a heading with its rank, two sentences on what happened, and one sentence starting with "So what:" that names the action or decision it implies. Keep the tone warm, direct and concise. Do not invent facts beyond the item text.`

// Item is the minimal shape the prompt builders need.
type Item struct {
	ID, Source, Title, Snippet string
}

// ItemLine renders one item the way it appears inside a prompt.
func ItemLine(it Item) string {
	return fmt.Sprintf("[%s] %s | %s - %s", it.ID, it.Source, it.Title, it.Snippet)
}

// ItemsBlock renders a list of items, one per line.
func ItemsBlock(items []Item) string {
	var b strings.Builder
	for i, it := range items {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(ItemLine(it))
	}
	return b.String()
}
