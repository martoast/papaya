package conductor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeSrc struct {
	snap Snapshot
	err  error
}

func (f *fakeSrc) Snapshot(context.Context, string) (Snapshot, error) { return f.snap, f.err }

func board(src Source) *Board {
	return New(src, func() time.Time { return time.Date(2026, 12, 6, 14, 5, 0, 0, time.UTC) }, time.UTC)
}

var at1402 = time.Date(2026, 12, 6, 14, 2, 0, 0, time.UTC).UnixMilli()

func TestOverviewLines(t *testing.T) {
	src := &fakeSrc{snap: Snapshot{
		Machines: []string{"hp", "mini"},
		Chats: []Chat{
			{ID: "t1", Name: "Neon", Machine: "omarchy", Provider: "claude", Model: "opus", State: "working", Since: at1402, Title: "Conductor page"},
			{ID: "t2", Name: "Henry2", Machine: "hp", Provider: "claude", State: "idle", Title: "conductor-core",
				LastAnswer: "**Done**: pushed conductor-core @abc. Tests pass.\nMore text."},
			{ID: "t3", Name: "Builder", Machine: "hp", Provider: "codex", State: "needs-you", Question: "Allow `rm -rf build`?\u202e"},
			{ID: "t4", Name: "Gem", Machine: "mini", Provider: "gemini", State: "limited", Failure: "usage limit until 15:00"},
			{ID: "t0", Name: "Conductor", Machine: "hp", Provider: "claude", State: "working", Self: true},
		},
		Tabs: []Tab{{Name: "Henry", Machine: "hp", State: "working", Message: "deploying conductor-integ"}},
	}}
	text, v := board(src).Overview(context.Background(), "alex")
	if v != 1 {
		t.Errorf("version %d", v)
	}
	for _, want := range []string{
		"Papaya overview, version 1 (14:05)",
		"machines: hp (4), mini (1), omarchy (1)",
		"waiting on the person: Builder",
		`chat "Neon" (on omarchy, claude opus): working since 14:02 on Conductor page`,
		`chat "Henry2" (on hp, claude): idle (conductor-core); last said: Done: pushed conductor-core @abc.`,
		"chat \"Builder\" (on hp, codex): NEEDS YOU: Allow `rm -rf build`?",
		`chat "Gem" (on mini, gemini): limited: usage limit until 15:00`,
		`chat "Conductor (you)"`,
		`tab "Henry" (on hp): working: deploying conductor-integ`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("overview lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "More text") || strings.Contains(text, "\u202e") {
		t.Errorf("overview carries more than the first sentence, or a format character:\n%s", text)
	}
}

func TestVersionsAndDiff(t *testing.T) {
	src := &fakeSrc{snap: Snapshot{Chats: []Chat{
		{ID: "t1", Name: "Neon", Machine: "omarchy", State: "working", Since: at1402},
		{ID: "t2", Name: "Henry2", Machine: "hp", State: "idle"},
	}}}
	b := board(src)
	ctx := context.Background()
	_, v1 := b.Overview(ctx, "alex")
	// Nothing changed: same version, and the diff says so.
	if _, v := b.Overview(ctx, "alex"); v != v1 {
		t.Fatalf("version moved without a change: %d -> %d", v1, v)
	}
	if text, v := b.Diff(ctx, "alex", v1); v != v1 || text != "No changes since version 1." {
		t.Errorf("diff = %q (%d)", text, v)
	}
	// Neon finishes, Henry2 goes, a new chat appears.
	src.snap.Chats = []Chat{
		{ID: "t1", Name: "Neon", Machine: "omarchy", State: "idle", LastAnswer: "Page done."},
		{ID: "t5", Name: "Probe", Machine: "hp", State: "working"},
	}
	text, v2 := b.Diff(ctx, "alex", v1)
	if v2 != 2 {
		t.Fatalf("version %d", v2)
	}
	want := "Changes since version 1 (now 2):\n" +
		`~ chat "Neon" (on omarchy): idle; last said: Page done.` + "\n" +
		`+ chat "Probe" (on hp): working` + "\n" +
		`- chat "Henry2" (on hp): gone (deleted, archived or closed)`
	if !strings.Contains(text, want) {
		t.Errorf("diff:\n%s\nwant:\n%s", text, want)
	}
	// Versions are per person.
	if _, v := b.Overview(ctx, "vel"); v != 1 {
		t.Errorf("another person's version %d", v)
	}
	// An unknown version answers everything.
	if text, _ := b.Diff(ctx, "alex", 99); !strings.Contains(text, "too old to compare") || !strings.Contains(text, "Papaya overview, version 2") {
		t.Errorf("unknown version: %s", text)
	}
	if text, _ := b.Diff(ctx, "alex", 0); !strings.HasPrefix(text, "Papaya overview, version 2") {
		t.Errorf("since 0: %s", text)
	}
}

func TestOldVersionsAreForgotten(t *testing.T) {
	src := &fakeSrc{}
	b := board(src)
	ctx := context.Background()
	for i := 0; i < keep+5; i++ {
		src.snap.Chats = []Chat{{ID: "t1", Name: "N", State: "working", Title: strings.Repeat("x", i%50+1) + string(rune('a'+i%26))}}
		b.Overview(ctx, "alex")
	}
	if text, _ := b.Diff(ctx, "alex", 1); !strings.Contains(text, "too old") {
		t.Errorf("version 1 still known after %d versions", keep+5)
	}
}

func TestSourceError(t *testing.T) {
	text, v := board(&fakeSrc{err: errors.New("store closed")}).Overview(context.Background(), "alex")
	if v != 0 || !strings.Contains(text, "unavailable") || !strings.Contains(text, "store closed") {
		t.Errorf("%q %d", text, v)
	}
}

func TestLedger(t *testing.T) {
	l, err := ParseLedger("")
	if err != nil || l.Intents == nil || l.Aliases == nil {
		t.Fatalf("empty ledger: %+v %v", l, err)
	}
	l = Ledger{Intents: []string{"  when Neon is done, tell Henry  ", ""}, Standing: []string{"read back every send"}, Aliases: map[string]string{"henry two": "Henry2"}}
	body, err := l.Encode()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseLedger(body)
	if err != nil || len(back.Intents) != 1 || back.Intents[0] != "when Neon is done, tell Henry" || back.Aliases["henry two"] != "Henry2" {
		t.Fatalf("round trip: %+v %v", back, err)
	}
	if txt := back.Text(); !strings.Contains(txt, `"henry two" means "Henry2"`) || !strings.Contains(txt, "- read back every send") {
		t.Errorf("text:\n%s", txt)
	}
	big := Ledger{}
	for i := 0; i < 20; i++ {
		big.Intents = append(big.Intents, strings.Repeat("x", 900))
	}
	if _, err := big.Encode(); err == nil || !strings.Contains(err.Error(), "at most 8192") {
		t.Errorf("oversized ledger: %v", err)
	}
	if _, err := (Ledger{Aliases: map[string]string{"x": " "}}).Encode(); err == nil {
		t.Error("an alias with no agent accepted")
	}
	if _, err := (Ledger{Standing: []string{strings.Repeat("é", 1001)}}).Encode(); err == nil || !strings.Contains(err.Error(), "shorten") {
		t.Errorf("an overlong entry: %v", err)
	}
	lp := Ledger{Projects: map[string]string{"papaya": "Papaya", "infra": "Henry"}}
	bp, err := lp.Encode()
	if err != nil {
		t.Fatalf("projects encode: %v", err)
	}
	backP, err := ParseLedger(bp)
	if err != nil || backP.Projects["papaya"] != "Papaya" || !strings.Contains(backP.Text(), `"papaya" -> "Papaya"`) {
		t.Fatalf("projects round-trip: %+v %v\n%s", backP, err, backP.Text())
	}
	if _, err := (Ledger{Projects: map[string]string{"papaya": " "}}).Encode(); err == nil {
		t.Error("blank project target accepted")
	}
}

func TestOverviewFolderSettledAndQueued(t *testing.T) {
	src := &fakeSrc{snap: Snapshot{
		Chats: []Chat{
			{ID: "t1", Name: "Papaya", Machine: "hp", Folder: "/home/hp/projects/papaya", Provider: "claude", Model: "opus", State: "working", Queued: 2, Title: "voice"},
			{ID: "t2", Name: "Old", Machine: "hp", Folder: "/var/tmp/scratch/work/demo", Provider: "codex", State: "idle", Settled: true},
		},
	}}
	out, _ := board(src).Overview(context.Background(), "alex")
	for _, want := range []string{"in ~/projects/papaya", "[2 queued]", "in …/work/demo", "idle, settled"} {
		if !strings.Contains(out, want) {
			t.Errorf("overview missing %q:\n%s", want, out)
		}
	}
}
