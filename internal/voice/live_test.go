package voice

import (
	"context"
	"encoding/json"
	"errors"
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
