package httpapi

import (
	"encoding/json"
	"testing"
)

// Colibrí's record (assistive-reach 737c354): which records are a live check,
// when it ends, and which name a tab Papaya can reach.
func TestNeedsYouRecord(t *testing.T) {
	parse := func(s string) needsYouRecord {
		var r needsYouRecord
		if err := json.Unmarshal([]byte(s), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := parse(`{"kind":"human_check","id":"143012-ab12cd","ts":1797290000000,"host":"omarchy2","site":"amazon.com","wait_s":120,"devtools":{"port":9556,"targetId":"0123456789abcdef0123456789abcdef"},"for":"alex@x"}`)
	if r.liveUntil() != 1797290000000+120_000 || !r.live() || r.For != "alex@x" {
		t.Fatalf("a live check: %+v until %d", r, r.liveUntil())
	}
	if s := parse(`{"kind":"human_check","id":"a","ts":1797290000,"wait_s":10}`); s.liveUntil() != 1797290000000+10_000 || s.live() {
		t.Fatalf("ts in seconds, no devtools: until %d live %v", s.liveUntil(), s.live())
	}
	if n := parse(`{"kind":"human_check","id":"a","ts":1797290000000,"wait_s":10,"devtools":null}`); n.live() {
		t.Fatal("null devtools is not live")
	}
	if bad := parse(`{"kind":"human_check","id":"a","ts":1797290000000,"wait_s":10,"devtools":{"port":9556,"targetId":"../browser"}}`); bad.live() {
		t.Fatal("a target id that is a path is not live")
	}
	if done := parse(`{"kind":"human_check_resolved","id":"143012-ab12cd","outcome":"passed","ms":4000}`); done.liveUntil() != 0 {
		t.Fatal("a resolved record is no check")
	}
}

// Who sees a check: the person it names; with none named, the admin only.
func TestVisibleChecks(t *testing.T) {
	s := &Server{chat: &Chat{}}
	live := func(id, forLogin string) humanCheckReading {
		return humanCheckReading{target: "node:x", rec: needsYouRecord{Kind: "human_check", ID: id, ThreadID: "source", ThreadName: "Helper", TS: 1_797_290_000_000, WaitS: 60, For: forLogin}}
	}
	s.chat.humanChecks.recs = map[string]humanCheckReading{"a": live("1", "bro@x"), "b": live("2", ""), "c": live("3", "other@x")}
	ids := func(f connFacts) map[string]bool {
		m := map[string]bool{}
		for _, c := range s.visibleChecks(f, 1_797_290_000_500) {
			m[c.ID] = true
		}
		return m
	}
	if rows := s.visibleChecks(connFacts{login: "bro@x", member: true}, 1_797_290_000_500); len(rows) != 1 || rows[0].ThreadID != "source" || rows[0].ThreadName != "Helper" {
		t.Fatalf("missing source chat: %+v", rows)
	}
	if got := ids(connFacts{login: "bro@x", member: true}); !got["1"] || got["2"] || got["3"] {
		t.Fatalf("the brother sees %v", got)
	}
	if got := ids(connFacts{login: "alex@x"}); got["1"] || !got["2"] || got["3"] {
		t.Fatalf("the admin sees %v", got)
	}
	if got := s.visibleChecks(connFacts{login: "bro@x", member: true}, 1_797_290_000_000+61_000); len(got) != 0 {
		t.Fatalf("an expired check is shown: %v", got)
	}
}

func TestHumanCheckStreamScope(t *testing.T) {
	var r needsYouRecord
	if err := json.Unmarshal([]byte(`{"kind":"human_check","id":"test","ts":1700000000000,"wait_s":60,"threadId":"a","devtools":{"port":9222,"targetId":"abc"}}`), &r); err != nil {
		t.Fatal(err)
	}
	if !sameCheck(r, r, r.TS+1) || sameCheck(r, r, r.liveUntil()) {
		t.Fatal("incorrect live window")
	}
	for _, change := range []string{`{"for":"other"}`, `{"threadId":"other"}`, `{"id":"new"}`, `{"kind":"human_check_resolved"}`, `{"devtools":{"port":9333,"targetId":"other"}}`} {
		var other needsYouRecord
		b, _ := json.Marshal(r)
		json.Unmarshal(b, &other)
		json.Unmarshal([]byte(change), &other)
		if sameCheck(r, other, r.TS+1) {
			t.Fatal(change)
		}
	}
	p := humanPointer{Phase: "down", X: .25, Y: .5}
	ev := p.event(1200, 720)
	if !p.valid() || ev["x"] != 300.0 || ev["y"] != 360.0 || ev["type"] != "mousePressed" {
		t.Fatal(ev)
	}
	p.X = 1.1
	if p.valid() {
		t.Fatal("outside frame")
	}
	p.X = 0
	p.Phase = "click"
	if p.valid() {
		t.Fatal("unexpected command")
	}
}
