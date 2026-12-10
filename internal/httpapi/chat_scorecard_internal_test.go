package httpapi

import (
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/store"
)

func TestScoreOf(t *testing.T) {
	min := int64(time.Minute / time.Millisecond)
	acts := []store.ConductorActivity{
		{At: 0, Kind: activityNoticed, ChatID: "a"},
		{At: 2 * min, Kind: activityActed, ChatID: "a", Text: "told a: next step"},
		{At: 3 * min, Kind: activityNoticed, ChatID: "b"},
		{At: 4 * min, Kind: activityNoticed, ChatID: "b"}, // the same episode
		{At: 13 * min, Kind: activityActed, ChatID: "b", Text: "answered b: staging"},
		{At: 14 * min, Kind: activityCorrected},
		{At: 15 * min, Kind: activityRepeat},
		{At: 16 * min, Kind: activityAsked},
		{At: 17 * min, Kind: activityPinged},
		{At: 18 * min, Kind: activityGoalMet},
	}
	sc := scoreOf(acts)
	if sc.Corrections != 2 || sc.Repeats != 1 || sc.DecidedAlone != 1 || sc.Asked != 2 || sc.GoalsMet != 1 || sc.Unblocked != 2 {
		t.Fatalf("%+v", sc)
	}
	if sc.UnblockMedian != 10*time.Minute {
		t.Fatalf("median %v", sc.UnblockMedian)
	}
	text := scorecardText(sc, scorecard{Corrections: 5, Repeats: 1})
	for _, want := range []string{"Corrections from the person: 2 (down from 5; should go down)", "Repeated mistakes", "same as last week", "median 10 min"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func TestSameRule(t *testing.T) {
	standing := []string{"Papaya deploys go straight to main once Sol signs off (2026-12-10, the person's correction)", "Never wake Alex for routine merges"}
	if got := sameRule(standing, "papaya deploys go straight to main once Sol signs off!"); got == "" {
		t.Fatal("the same rule, reworded only in case and punctuation, not found")
	}
	if got := sameRule(standing, "Use the cheaper model for Colibri"); got != "" {
		t.Fatalf("a new rule matched %q", got)
	}
}
