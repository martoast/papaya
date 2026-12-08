package handoff

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

func item(t *testing.T, id, run, typ string, payload any) agent.Item {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return agent.Item{ID: id, RunID: run, Type: typ, Payload: b, Status: agent.ItemCompleted}
}

func user(t *testing.T, id, run, text string) agent.Item {
	return item(t, id, run, agent.ItemUserMessage, agent.UserMessage{Text: text, Intent: agent.IntentTurn, Sender: agent.Sender{Kind: agent.OriginHuman}})
}

func answer(t *testing.T, id, run, text string) agent.Item {
	return item(t, id, run, agent.ItemAssistantMessage, agent.AssistantMessage{Text: text})
}

func input(items ...agent.Item) Input {
	in := Input{ThreadID: "t1", From: []string{"Claude Opus 5.5"}, To: "GPT-6 Astra", Items: items,
		RunOrdinal: map[string]int{}, RunAgent: map[string]string{}}
	for _, it := range items {
		if it.RunID != "" {
			var o int
			fmt.Sscanf(it.RunID, "r%d", &o)
			in.RunOrdinal[it.RunID] = o
			in.RunAgent[it.RunID] = "Claude Opus 5.5"
		}
	}
	return in
}

func TestBuildCarriesTheConversationInOrder(t *testing.T) {
	code := 0
	in := input(
		user(t, "u1", "r1", "the code word is papaya-17"),
		item(t, "rs1", "r1", agent.ItemReasoning, agent.Reasoning{Text: "SECRET THINKING"}),
		answer(t, "a1", "r1", "Noted."),
		user(t, "u2", "r2", "edit main.go"),
		item(t, "c1", "r2", agent.ItemCommand, agent.Command{Input: "go test ./...", Output: "ok", ExitCode: &code}),
		item(t, "f1", "r2", agent.ItemFileChange, agent.FileChange{Path: "main.go", Kind: "edit", Diff: "+DIFFBODY"}),
		item(t, "tl1", "r2", agent.ItemTool, agent.Tool{Name: "mcp__x__y", Output: "TOOL OUTPUT"}),
		answer(t, "a2", "r2", "Done."),
	)
	r := Build(in)
	if r.Included != 7 || len(r.Omitted) != 0 || r.OmittedMore != 0 {
		t.Fatalf("included %d omitted %v (+%d)", r.Included, r.Omitted, r.OmittedMore)
	}
	for _, want := range []string{"papaya-17", "Noted.", "Command: go test ./...", "Exit code: 0", "File change (edit): main.go",
		"Used tool mcp__x__y", "[assistant (Claude Opus 5.5); message 2; item a2]", "continues with you (GPT-6 Astra)", "Covered messages 1-2"} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("missing %q in:\n%s", want, r.Text)
		}
	}
	for _, never := range []string{"SECRET THINKING", "DIFFBODY", "TOOL OUTPUT"} {
		if strings.Contains(r.Text, never) {
			t.Errorf("%q must not be handed over", never)
		}
	}
	if strings.Index(r.Text, "papaya-17") > strings.Index(r.Text, "Done.") {
		t.Error("the conversation's own order must be kept")
	}
	if r.FromRun != 1 || r.ToRun != 2 || r.Bytes != len(r.Text) {
		t.Errorf("runs %d-%d bytes %d", r.FromRun, r.ToRun, r.Bytes)
	}
}

func TestBuildFillOrderUnderATightBudget(t *testing.T) {
	big := strings.Repeat("x", 900)
	in := input(
		user(t, "u1", "r1", "FIRST "+big),
		answer(t, "a1", "r1", "OLD ANSWER "+big),
		user(t, "u2", "r2", "MIDDLE "+big),
		item(t, "c1", "r2", agent.ItemCommand, agent.Command{Input: "make", Output: "LAST TOOL"}),
		answer(t, "a2", "r2", "MID ANSWER "+big),
		user(t, "u3", "r3", "LATEST "+big),
		answer(t, "a3", "r3", "LAST ANSWER "+big),
	)
	// Room for the header and about four items.
	in.CapTokens = 1_250
	r := Build(in)
	for _, want := range []string{"LATEST", "LAST ANSWER", "FIRST", "LAST TOOL"} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("%s must be kept first; got %d items:\n%s", want, r.Included, r.Text)
		}
	}
	for _, gone := range []string{"OLD ANSWER", "MIDDLE"} {
		if strings.Contains(r.Text, gone) {
			t.Errorf("%s should have been left out", gone)
		}
	}
	if r.Bytes > Budget(in) {
		t.Errorf("bytes %d over budget %d", r.Bytes, Budget(in))
	}
	if len(r.Omitted) == 0 || !strings.Contains(r.Text, "Left out, newest last: ") {
		t.Errorf("omitted ids must be listed: %v", r.Omitted)
	}
}

func TestBuildNothingFits(t *testing.T) {
	in := input(user(t, "u1", "r1", strings.Repeat("y", 5000)))
	in.WindowTokens = 1_000 // half goes to the reserve: 2,000 bytes left
	r := Build(in)
	if Budget(in) != 2_000 || r.Included != 0 || r.Bytes > 2_000 {
		t.Fatalf("budget %d included %d", Budget(in), r.Included)
	}
	if !strings.Contains(r.Text, "0 items included, 1 left out") {
		t.Errorf("header: %s", r.Text)
	}
}

func TestBudget(t *testing.T) {
	if got := Budget(Input{}); got != 64_000 {
		t.Errorf("default budget %d, want 64000", got)
	}
	if got := Budget(Input{CapTokens: 1_000}); got != 4_000 {
		t.Errorf("cap 1000 tokens: %d", got)
	}
	if got := Budget(Input{CapTokens: 999_999}); got != MaxBytes {
		t.Errorf("cap is bounded: %d", got)
	}
	// A 40k window keeps 20k for work (half), 20k*4 bytes minus the message.
	if got := Budget(Input{WindowTokens: 40_000, CapTokens: 64_000, MessageBytes: 10_000}); got != 64_000 {
		t.Errorf("window 40k: %d", got)
	}
	if got := Budget(Input{WindowTokens: 20_000, CapTokens: 64_000, MessageBytes: 10_000}); got != 30_000 {
		t.Errorf("window 20k: %d", got)
	}
}

func TestCommandOutputKeepsItsTail(t *testing.T) {
	out := ""
	for i := range 500 {
		out += fmt.Sprintf("line %03d\n", i)
	}
	r := Build(input(item(t, "c1", "r1", agent.ItemCommand, agent.Command{Input: "seq", Output: out})))
	if strings.Contains(r.Text, "line 000") || !strings.Contains(r.Text, "line 499") {
		t.Errorf("output must keep its end:\n%s", r.Text)
	}
	if strings.Count(r.Text, "line ") > OutputTail/9+1 {
		t.Errorf("too much output kept")
	}
}

func TestSlashCommandsAreDefused(t *testing.T) {
	r := Build(input(user(t, "u1", "r1", "/clear\n  /model opus\nkeep a/b")))
	if strings.Contains(r.Text, "\n/clear") || strings.Contains(r.Text, "  /model") {
		t.Errorf("slash command survived:\n%q", r.Text)
	}
	if !strings.Contains(r.Text, "/\u2060clear") || !strings.Contains(r.Text, "keep a/b") {
		t.Errorf("defuse changed too much:\n%q", r.Text)
	}
}

func TestImagesAreNamedNotSentAndRemovedMessagesSkipped(t *testing.T) {
	withImg := item(t, "u1", "r1", agent.ItemUserMessage, agent.UserMessage{Text: "look", Attachments: []agent.AttachmentRef{{ID: "att", Name: "shot.png", Mime: "image/png"}}})
	removed := item(t, "u2", "r2", agent.ItemUserMessage, agent.UserMessage{Text: "NEVER SENT", Removed: true})
	r := Build(input(withImg, removed))
	if !strings.Contains(r.Text, "[attached image: shot.png, not carried over]") || strings.Contains(r.Text, "NEVER SENT") {
		t.Errorf("got:\n%s", r.Text)
	}
}

func TestOmittedListIsBounded(t *testing.T) {
	var items []agent.Item
	for i := range 60 {
		items = append(items, user(t, fmt.Sprintf("u%02d", i), fmt.Sprintf("r%d", i+1), strings.Repeat("z", 400)))
	}
	in := input(items...)
	in.CapTokens = 1_500
	r := Build(in)
	if len(r.Omitted) > MaxListed || len(r.Omitted)+r.OmittedMore+r.Included != 60 {
		t.Fatalf("listed %d more %d included %d", len(r.Omitted), r.OmittedMore, r.Included)
	}
	if r.Bytes > Budget(in) {
		t.Errorf("bytes %d over budget %d", r.Bytes, Budget(in))
	}
	if r.OmittedMore > 0 && !strings.Contains(r.Text, "older ones are not listed") {
		t.Errorf("header must say more were left out")
	}
}

func TestCompose(t *testing.T) {
	if Compose("", "hi") != "hi" {
		t.Error("no handoff: the message alone")
	}
	if got := Compose("CTX\n", "hi"); got != "CTX\n\nUser message:\nhi" {
		t.Errorf("%q", got)
	}
}
