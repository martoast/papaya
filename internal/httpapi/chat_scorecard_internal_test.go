package httpapi

import (
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/store"
)

func TestResponseOf(t *testing.T) {
	min := int64(time.Minute / time.Millisecond)
	n, med := responseOf([]store.ConductorActivity{
		{At: 0, Kind: activityNoticed, ChatID: "a"},
		{At: 2 * min, Kind: activityActed, ChatID: "a"},
		{At: 3 * min, Kind: activityNoticed, ChatID: "b"},
		{At: 4 * min, Kind: activityNoticed, ChatID: "b"}, // the same episode
		{At: 13 * min, Kind: activityActed, ChatID: "b"},
		{At: 14 * min, Kind: activityActed, ChatID: "c"}, // never flagged
	})
	if n != 2 || med != 10*time.Minute {
		t.Fatalf("%d %v", n, med)
	}
	text := scorecardText(scorecard{Corrections: 2, Responded: n, ResponseMedian: med, Partial: true}, scorecard{Corrections: 5})
	for _, want := range []string{"(as the Conductor logged them): 2 (down from 5; should go down)", "median 10 min", "PARTIAL"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func TestSameRule(t *testing.T) {
	rules := []string{"Papaya deploys go straight to main once Sol signs off (2026-12-10" + learnedSuffix, "Never wake Alex for routine merges"}
	if got := sameRule(rules, "papaya deploys go straight to main once Sol signs off!"); got == "" {
		t.Fatal("the same rule, reworded only in case and punctuation, not found")
	}
	if got := sameRule(rules, "Use the cheaper model for Colibri"); got != "" {
		t.Fatalf("a new rule matched %q", got)
	}
	if got := sameRule(rules, "Never wake Alex"); got != "" {
		t.Fatalf("a narrower rule collapsed into %q", got)
	}
}
