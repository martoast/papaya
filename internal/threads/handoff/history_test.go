package handoff

import (
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

func historyFixture(t *testing.T) ([]agent.Item, []HistoryRun) {
	long := strings.Repeat("x", OutputTail+500) + "THE-END"
	code := 1
	items := []agent.Item{
		user(t, "u1", "r1", "Deploy the shop"),
		item(t, "c1", "r1", agent.ItemCommand, agent.Command{Input: "make deploy", Output: "START-OF-OUTPUT " + long, ExitCode: &code}),
		item(t, "f1", "r1", agent.ItemFileChange, agent.FileChange{Path: "main.go", Kind: "edit", Diff: "-old\n+new"}),
		item(t, "x1", "r1", agent.ItemTool, agent.Tool{Name: "fetch", Input: []byte(`{"url":"https://a"}`), Output: "tool said hi"}),
		answer(t, "a1", "r1", "Deploy failed: Error 1033 at the tunnel"),
		user(t, "u2", "r2", "Try again with ünïcode"),
		answer(t, "a2", "r2", "Done, it is live."),
	}
	runs := []HistoryRun{{ID: "r1", Ordinal: 1, Label: "Claude (opus)"}, {ID: "r2", Ordinal: 2, Label: "Codex (gpt-6)"}}
	return items, runs
}

func TestHistoryOutline(t *testing.T) {
	items, runs := historyFixture(t)
	out, err := History("t1", items, runs, HistoryQuery{}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"messages 1-2", "#1 user: Deploy the shop", "→ Claude (opus): Deploy failed", "#2 user: Try again", "→ Codex (gpt-6): Done"} {
		if !strings.Contains(out, want) {
			t.Errorf("outline lacks %q:\n%s", want, out)
		}
	}
	out, _ = History("t1", items, runs, HistoryQuery{Before: 2}, false)
	if strings.Contains(out, "#2") || !strings.Contains(out, "#1") {
		t.Errorf("before 2:\n%s", out)
	}
}

func TestHistoryMessageIsWhole(t *testing.T) {
	items, runs := historyFixture(t)
	out, _ := History("t1", items, runs, HistoryQuery{Message: 1}, false)
	for _, want := range []string{"answered by Claude (opus)", "START-OF-OUTPUT", "THE-END", "+new", `"url":"https://a"`, "tool said hi", "Exit code: 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("message 1 lacks %q", want)
		}
	}
	if strings.Contains(out, "Try again") {
		t.Error("message 1 shows message 2")
	}
	out, _ = History("t1", items, runs, HistoryQuery{Message: 9}, false)
	if !strings.Contains(out, "nothing to read") {
		t.Errorf("missing message: %s", out)
	}
}

func TestHistoryItemPages(t *testing.T) {
	big := strings.Repeat("é", HistoryBytes) // two bytes each: pages cut mid-rune unless aligned
	items := []agent.Item{user(t, "u1", "r1", "go"), item(t, "c1", "r1", agent.ItemCommand, agent.Command{Input: "cat", Output: big})}
	runs := []HistoryRun{{ID: "r1", Ordinal: 1}}
	out, err := History("t1", items, runs, HistoryQuery{Item: "c1"}, false)
	if err != nil || !strings.Contains(out, "(more: call again with offset ") {
		t.Fatalf("first page: %v %q", err, out[len(out)-80:])
	}
	var got strings.Builder
	off, pages := 0, 0
	for {
		page, err := History("t1", items, runs, HistoryQuery{Item: "c1", Offset: off}, false)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		body := page[strings.IndexByte(page, '\n')+1:]
		i := strings.LastIndex(body, "\n(more: call again with offset ")
		if i < 0 {
			got.WriteString(body)
			break
		}
		got.WriteString(body[:i])
		var n int
		for _, c := range body[i+len("\n(more: call again with offset "):] {
			if c < '0' || c > '9' {
				break
			}
			n = n*10 + int(c-'0')
		}
		if n <= off || pages > 5 {
			t.Fatalf("paging does not advance: %d -> %d", off, n)
		}
		off = n
	}
	if want := "Command: cat\n" + big; got.String() != want {
		t.Errorf("pages joined differ from the item (%d vs %d bytes, %d pages)", got.Len(), len(want), pages)
	}
	if _, err := History("t1", items, runs, HistoryQuery{Item: "nope"}, false); err == nil {
		t.Error("unknown item answered")
	}
	if _, err := History("t1", items, runs, HistoryQuery{Item: "c1", Offset: 1 << 30}, false); err == nil {
		t.Error("offset past the end answered")
	}
}

func TestHistorySearch(t *testing.T) {
	items, runs := historyFixture(t)
	out, _ := History("t1", items, runs, HistoryQuery{Query: "error 1033"}, false)
	if !strings.Contains(out, "1 matches") || !strings.Contains(out, "item a1") || !strings.Contains(out, "Error 1033") {
		t.Errorf("search:\n%s", out)
	}
	out, _ = History("t1", items, runs, HistoryQuery{Query: "THE-END"}, false)
	if !strings.Contains(out, "item c1") {
		t.Errorf("search misses the end of a long output:\n%s", out)
	}
	out, _ = History("t1", items, runs, HistoryQuery{Query: "ünïcode"}, false)
	if !strings.Contains(out, "item u2") {
		t.Errorf("unicode search:\n%s", out)
	}
	out, _ = History("t1", items, runs, HistoryQuery{Query: "zebra"}, true)
	if !strings.Contains(out, "Nothing in this chat matches") || !strings.Contains(out, "newest part") {
		t.Errorf("no match:\n%s", out)
	}
}
