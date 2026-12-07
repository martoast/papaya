package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeConn replays provider events (shapes taken from a real GPT-Live
// session) and records what the call sends.
type fakeConn struct {
	in   chan string
	out  chan []byte
	once sync.Once
	mu   sync.Mutex
	sent []map[string]any
}

func (f *fakeConn) Incoming() <-chan []byte {
	f.once.Do(func() {
		f.out = make(chan []byte)
		go func() {
			for m := range f.in {
				f.out <- []byte(m)
			}
			close(f.out)
		}()
	})
	return f.out
}
func (f *fakeConn) Send(v any) bool {
	b, _ := json.Marshal(v)
	var m map[string]any
	json.Unmarshal(b, &m)
	f.mu.Lock()
	f.sent = append(f.sent, m)
	f.mu.Unlock()
	return true
}
func (f *fakeConn) Close() {}

func collect(t *testing.T, c *liveCall) []Event {
	t.Helper()
	var out []Event
	timeout := time.After(3 * time.Second)
	for {
		select {
		case e, ok := <-c.Events():
			if !ok {
				return out
			}
			out = append(out, e)
		case <-timeout:
			t.Fatal("events never closed")
		}
	}
}

func TestLiveCallCaptionsAndDelegation(t *testing.T) {
	f := &fakeConn{in: make(chan string, 32)}
	for _, m := range []string{
		`{"type":"session.input_transcript.delta","delta":" Is Neon","start_ms":1200,"end_ms":1400}`,
		`{"type":"session.input_transcript.delta","delta":" done?","start_ms":1400,"end_ms":1600}`,
		`{"type":"session.delegation.created","offset_ms":7400,"delegation":{"id":"item_1","type":"delegation","target":"client"}}`,
		`{"type":"session.output_transcript.delta","delta":" Checking","start_ms":7600,"end_ms":7800}`,
		`{"type":"session.input_transcript.delta","delta":" and tell Henry2","start_ms":9000,"end_ms":9200}`,
		`{"type":"session.delegation.created","delegation":{"id":"item_2"}}`,
		`{"type":"session.closed","reason":"close_requested","usage":{"seconds":22}}`,
	} {
		f.in <- m
	}
	c := newLiveCall("live_x", f)
	ev := collect(t, c)
	var dels []Event
	var finals []string
	for _, e := range ev {
		switch e.Kind {
		case EventDelegate:
			dels = append(dels, e)
		case EventCaption:
			if e.Final {
				finals = append(finals, e.Who+":"+e.Text)
			}
		}
	}
	if len(dels) != 2 || dels[0].Delegation != "item_1" || dels[0].Text != "Is Neon done?" || dels[1].Text != "and tell Henry2" {
		t.Fatalf("delegations %+v", dels)
	}
	if strings.Join(finals, "|") != "you:Is Neon done?|agent:Checking|you:and tell Henry2" {
		t.Fatalf("final captions %q", finals)
	}
	last := ev[len(ev)-1]
	if last.Kind != EventEnded || last.Reason != "close_requested" || last.Seconds != 22 {
		t.Fatalf("last %+v", last)
	}
}

func TestLiveCallAppendsAreClippedAndShaped(t *testing.T) {
	f := &fakeConn{in: make(chan string)}
	c := newLiveCall("live_x", f)
	c.Say(context.Background(), "item_1", strings.Repeat("word. ", 1000))
	c.Know(context.Background(), "", "overview")
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) != 2 {
		t.Fatalf("sent %v", f.sent)
	}
	s := f.sent[0]
	if s["type"] != "session.commentary.append" || s["delegation_id"] != "item_1" || len(s["content"].(string)) > maxAppend+4 || s["event_id"] == "" {
		t.Fatalf("say %v", s)
	}
	if k := f.sent[1]; k["type"] != "session.thinking.append" || k["delegation_id"] != nil {
		t.Fatalf("know %v", k)
	}
	close(f.in)
}

func TestLiveOffWithoutKey(t *testing.T) {
	if _, _, err := (&Live{}).Start(context.Background(), "v=0", Options{}); !errors.Is(err, ErrOff) {
		t.Fatalf("err %v", err)
	}
}

// A delegation carries the call so far, both sides (the provider gives it
// no transcript of its own).
func TestDelegationCarriesTheCallSoFar(t *testing.T) {
	f := &fakeConn{in: make(chan string, 32)}
	for _, m := range []string{
		`{"type":"session.output_transcript.delta","delta":" Hi Alex, the builder is still working."}`,
		`{"type":"session.input_transcript.delta","delta":" Stop it and run the tests instead."}`,
		`{"type":"session.delegation.created","delegation":{"id":"d1"}}`,
		`{"type":"session.output_transcript.delta","delta":" On it."}`,
		`{"type":"session.input_transcript.delta","delta":" Same for Neon."}`,
		`{"type":"session.delegation.created","delegation":{"id":"d2"}}`,
		`{"type":"session.closed","reason":"close_requested"}`,
	} {
		f.in <- m
	}
	var dels []Event
	for _, e := range collect(t, newLiveCall("live_x", f)) {
		if e.Kind == EventDelegate {
			dels = append(dels, e)
		}
	}
	if len(dels) != 2 || dels[1].Text != "Same for Neon." {
		t.Fatalf("%+v", dels)
	}
	want := "Voice: Hi Alex, the builder is still working.\nPerson: Stop it and run the tests instead.\nVoice: On it.\nPerson: Same for Neon."
	if dels[1].Context != want {
		t.Fatalf("context %q", dels[1].Context)
	}
}

// The overview and the greeting are the session's initial input; the
// checks are a Decisions trigger on the model's own transcript.
func TestSessionConfigStartsWithContextAndChecks(t *testing.T) {
	cfg := (&Live{}).sessionConfig(Options{Instructions: "be brief", Context: "Status: builder working", Opening: "Greet now",
		Checks: []Check{{Name: "claims_done", Instructions: "Does it claim done?"}, {Name: "ends_call", Instructions: "Done?", OnPerson: true}}})
	b, _ := json.Marshal(cfg)
	var got struct {
		Input []struct {
			Type, Role string
			Content    []struct{ Type, Text string }
		}
		Triggers []struct {
			Type      string `json:"type"`
			EventType string `json:"event_type"`
			Decisions struct {
				Questions []struct{ Type, Name, Instructions string }
			}
		}
		Delegation struct{ Type string }
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Input) != 2 || got.Input[0].Role != "developer" || got.Input[0].Content[0].Type != "input_text" ||
		got.Input[0].Content[0].Text != "Status: builder working" || got.Input[1].Content[0].Text != "Greet now" {
		t.Fatalf("input %s", b)
	}
	if len(got.Triggers) != 2 || got.Triggers[1].EventType != "session.input_transcript.delta" || got.Triggers[1].Decisions.Questions[0].Name != "ends_call" ||
		got.Triggers[0].Type != "decisions" || got.Triggers[0].EventType != "session.output_transcript.delta" ||
		got.Triggers[0].Decisions.Questions[0].Type != "predicate" || got.Triggers[0].Decisions.Questions[0].Name != "claims_done" {
		t.Fatalf("triggers %s", b)
	}
	if got.Delegation.Type != "client" {
		t.Fatalf("delegation %s", b)
	}
	// Nothing to give: no input, no triggers.
	b, _ = json.Marshal((&Live{}).sessionConfig(Options{Instructions: "x"}))
	if strings.Contains(string(b), `"input"`) || strings.Contains(string(b), `"triggers"`) {
		t.Fatalf("empty %s", b)
	}
}

// A check's answer is an event; a directive is session.instructions.append.
func TestChecksAndInstructions(t *testing.T) {
	f := &fakeConn{in: make(chan string, 8)}
	f.in <- `{"type":"decision.event","delegation_id":null,"trigger_id":"trg_1","source_event_type":"session.output_transcript.delta","source_event_id":"evt_9","event":{"type":"decision.completed","decision":{"answers":[{"type":"predicate","name":"claims_done","probability":0.91}]}}}`
	f.in <- `{"type":"session.closed","reason":"close_requested"}`
	c := newLiveCall("live_x", f)
	var checks []Event
	for _, e := range collect(t, c) {
		if e.Kind == EventCheck {
			checks = append(checks, e)
		}
	}
	if len(checks) != 1 || checks[0].Check != "claims_done" || checks[0].Probability != 0.91 {
		t.Fatalf("%+v", checks)
	}
	_ = c.Instruct(context.Background(), "Correct yourself.")
	f.mu.Lock()
	defer f.mu.Unlock()
	last := f.sent[len(f.sent)-1]
	if last["type"] != "session.instructions.append" || last["content"] != "Correct yourself." || last["delegation_id"] != nil {
		t.Fatalf("%v", last)
	}
}

// A provider error says its code, the field it names and which of our
// events it was about; never its message.
func TestProviderErrorNamesTheField(t *testing.T) {
	f := &fakeConn{in: make(chan string, 8)}
	c := newLiveCall("live_x", f)
	_ = c.Say(context.Background(), "", "hello")
	f.mu.Lock()
	id := f.sent[0]["event_id"].(string)
	f.mu.Unlock()
	f.in <- `{"type":"error","error":{"type":"invalid_request_error","code":"invalid_value","param":"delegation_id","event_id":"` + id + `","message":"secret value sk-abc in here"}}`
	f.in <- `{"type":"session.closed","reason":"close_requested"}`
	var errs []string
	for _, e := range collect(t, c) {
		if e.Kind == EventError {
			errs = append(errs, e.Text)
		}
	}
	if len(errs) != 1 || errs[0] != "invalid_value param=delegation_id on=session.commentary.append" {
		t.Fatalf("%q", errs)
	}
}

// Long context goes in pieces within the provider's bound, cut at line ends.
func TestKnowSplitsLongContext(t *testing.T) {
	f := &fakeConn{in: make(chan string)}
	c := newLiveCall("live_x", f)
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, fmt.Sprintf("chat %q (on hp, claude opus): idle; last said: line %d of the board.", fmt.Sprint("agent", i), i))
	}
	lines = append(lines, strings.Repeat("x", 1500))
	_ = c.Know(context.Background(), "", strings.Join(lines, "\n"))
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) < 5 {
		t.Fatalf("not split: %d", len(f.sent))
	}
	var all []string
	for _, s := range f.sent {
		content := s["content"].(string)
		if s["type"] != "session.thinking.append" || len([]rune(content)) > maxAppend {
			t.Fatalf("%v (%d runes)", s["type"], len([]rune(content)))
		}
		all = append(all, content)
	}
	joined := strings.Join(all, "\n")
	if !strings.Contains(joined, "line 0 of the board.") || !strings.Contains(joined, "line 39 of the board.") {
		t.Fatal("a line was lost")
	}
	close(f.in)
}
