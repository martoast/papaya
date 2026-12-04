package threads

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

func TestTitleFrom(t *testing.T) {
	long := "Please look at why the deploy script fails on the second machine after the upgrade"
	cjk := strings.Repeat("日本語のテキスト", 10)
	for _, c := range []struct{ name, in, want string }{
		{"plain", "Fix the login page", "Fix the login page"},
		{"whitespace collapsed", "  Fix\tthe   login page  ", "Fix the login page"},
		{"first line only", "Fix the login page\nIt breaks on Safari.\nThanks", "Fix the login page"},
		{"blank lines first", "\n\n  \nSecond line wins\nnot this", "Second line wins"},
		{"long, cut at a word", long, "Please look at why the deploy script fails on the second…"},
		{"code fence", "```go\nfunc main() {}\n```", "func main() {}"},
		{"fence after text", "Why does this panic?\n```\npanic: nil map\n```", "Why does this panic?"},
		{"inline code and emphasis", "Rename `oldName` to **newName** in ~~all~~ files", "Rename oldName to newName in all files"},
		{"heading and list", "## - [ ] Add tests for the parser", "Add tests for the parser"},
		{"quote and number", "> 1. Ship it", "Ship it"},
		{"link", "Read [the guide](https://example.com/guide) first", "Read the guide first"},
		{"slash command", "/review the last commit please", "the last commit please"},
		{"mention", "@helper: can you check the build", "can you check the build"},
		{"only a command", "/compact", "/compact"},
		{"a path is not a command", "/etc/hosts has a stale entry", "/etc/hosts has a stale entry"},
		{"control characters", "Fix\x00 the\x1b[31m bug\u200b now", "Fix the [31m bug now"},
		{"only whitespace", " \n\t \n ", ""},
		{"only symbols", "*** --- ### ...\n```\n```", ""},
		{"empty", "", ""},
		{"emoji is printable", "🎉", "🎉"},
		{"non-Latin, cut on a rune", cjk, string([]rune(cjk)[:titleMax-1]) + "…"},
		{"one long word", strings.Repeat("a", 100), strings.Repeat("a", titleMax-1) + "…"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := titleFrom(c.in)
			if got != c.want {
				t.Fatalf("titleFrom(%q) = %q, want %q", c.in, got, c.want)
			}
			if !utf8.ValidString(got) || utf8.RuneCountInString(got) > titleMax {
				t.Fatalf("title %q: %d characters", got, utf8.RuneCountInString(got))
			}
			if strings.ContainsFunc(got, unicode.IsControl) {
				t.Fatalf("title %q has a control character", got)
			}
		})
	}
}

// batchStore keeps every batch committed, to see what went together.
type batchStore struct {
	store.Store
	mu      sync.Mutex
	batches []store.Batch
}

func (s *batchStore) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	s.mu.Lock()
	s.batches = append(s.batches, b)
	s.mu.Unlock()
	return s.Store.CommitBatch(ctx, threadID, b)
}

// The first message of an unnamed thread titles it, in the batch that holds
// the message, with the thread event the sidebar reads; later messages leave
// it; it survives a restart.
func TestTheFirstMessageTitlesTheThread(t *testing.T) {
	h := newHarness(t)
	bs := &batchStore{Store: h.mem}
	h.st = bs
	h.m.Close()
	h.m = h.newManager()
	th := h.create(echoAgent())
	if th.Title != "" {
		t.Fatalf("a new thread has a title: %q", th.Title)
	}
	want := "Fix the flaky upload test"
	ack := h.send(th.ID, "## Fix the flaky upload test\nIt fails one run in ten.")
	if got := h.thread(th.ID).Title; got != want {
		t.Fatalf("title %q, want %q", got, want)
	}

	bs.mu.Lock()
	var found bool
	for _, b := range bs.batches {
		holds := false
		for _, it := range b.Items {
			holds = holds || it.ID == ack.ItemID
		}
		if !holds {
			continue
		}
		found = true
		if b.ThreadPatch == nil || b.ThreadPatch.Title == nil || *b.ThreadPatch.Title != want {
			t.Fatalf("the batch with the first message does not set the title: %+v", b.ThreadPatch)
		}
		var announced bool
		for _, ev := range b.Events {
			if ev.Kind != agent.EventThread {
				continue
			}
			var row agent.Thread
			if err := json.Unmarshal(ev.Payload, &row); err != nil {
				t.Fatal(err)
			}
			announced = announced || row.Title == want
		}
		if !announced {
			t.Fatal("the batch with the first message has no thread event with the title")
		}
		break
	}
	bs.mu.Unlock()
	if !found {
		t.Fatal("no batch held the first message")
	}

	waitFor(t, "the first turn over", func() bool { return h.thread(th.ID).ActiveRunID == "" })
	h.send(th.ID, "Now something else entirely")
	waitFor(t, "the second turn over", func() bool { return h.thread(th.ID).ActiveRunID == "" })
	if got := h.thread(th.ID).Title; got != want {
		t.Fatalf("a second message changed the title to %q", got)
	}

	h.m.Close()
	h.m = h.newManager()
	if got := snapshotOf(t, h, th.ID).Thread.Title; got != want {
		t.Fatalf("after a restart the title is %q", got)
	}
}

// A thread the person named gets no generated title; one named after its
// title keeps both, and the page shows the name.
func TestANamedThreadIsNotTitled(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	name := "helper"
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Name: &name})
	h.send(th.ID, "Look at the build")
	if got := h.thread(th.ID); got.Title != "" || got.Name != name {
		t.Fatalf("a named thread: name %q title %q", got.Name, got.Title)
	}

	other := h.create(echoAgent())
	h.send(other.ID, "Look at the logs")
	waitFor(t, "the turn over", func() bool { return h.thread(other.ID).ActiveRunID == "" })
	renamed := "logs"
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: other.ID, Name: &renamed})
	if got := h.thread(other.ID); got.Title != "Look at the logs" || got.Name != renamed {
		t.Fatalf("renamed after titling: name %q title %q", got.Name, got.Title)
	}
}

// A first message with nothing printable leaves the thread untitled, and the
// second message does not title it either: only the first message does.
func TestOnlyTheFirstMessageTitles(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	h.send(th.ID, "...")
	waitFor(t, "the turn over", func() bool { return h.thread(th.ID).ActiveRunID == "" })
	h.send(th.ID, "A real question")
	waitFor(t, "the turn over", func() bool { return h.thread(th.ID).ActiveRunID == "" })
	if got := h.thread(th.ID).Title; got != "" {
		t.Fatalf("a later message titled the thread: %q", got)
	}
}
