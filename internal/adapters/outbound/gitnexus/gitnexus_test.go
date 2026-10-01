package gitnexus

import "testing"

const detect = `Changes: 3 files, 4 symbols
Risk level: medium

Changed symbols:
  Function startup → libs/telemetry/src/lib/startup.ts
  Symbol The judge → docs/design/the-judge.md
  Method drain → libs/events/core/src/lib/pubsub/streams.ts
  Symbol Closing epic 3: ` + "`Judge`" + `, locally → docs/notes/closing.md
... and 0 more

Affected execution flows:
  • AnswersFor → Normalise (5 steps) — changed: answerFor
`

func TestParseChangedAndRank(t *testing.T) {
	syms := ParseChanged(detect)
	if len(syms) != 4 {
		t.Fatalf("want 4 symbols, got %+v", syms)
	}
	if syms[3].Name != "Closing epic 3: `Judge`, locally" || syms[3].File != "docs/notes/closing.md" {
		t.Fatalf("got %+v", syms[3])
	}
	code, prose := Rank(syms)
	if len(code) != 2 || code[0].Name != "startup" || len(prose) != 2 {
		t.Fatalf("code %+v prose %+v", code, prose)
	}
}
