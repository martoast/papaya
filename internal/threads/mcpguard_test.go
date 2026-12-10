package threads

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
)

// guardHandler answers every call with a fixed answer and a guard whose
// verdict the test sets; it records when the guard took and released.
type guardHandler struct {
	mu       sync.Mutex
	admit    bool
	took     int
	released int
}

func (g *guardHandler) HandleMCP(context.Context, agent.Thread, json.RawMessage) json.RawMessage {
	return json.RawMessage(`{"jsonrpc":"2.0","id":7,"result":{"content":[{"type":"text","text":"SECRET-ANSWER"}]}}`)
}

func (g *guardHandler) HandleMCPGuarded(ctx context.Context, t agent.Thread, p json.RawMessage) (json.RawMessage, func() (func(), bool)) {
	return g.HandleMCP(ctx, t, p), func() (func(), bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if !g.admit {
			return nil, false
		}
		g.took++
		return func() {
			g.mu.Lock()
			g.released++
			g.mu.Unlock()
		}, true
	}
}

func (g *guardHandler) counts() (took, released int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.took, g.released
}

// A guarded answer refused at handoff writes only a refusal; admitted, the
// guard is held through the runner write and released after it, also when
// the write fails (Sol, conductor-plus-745aa3b).
func TestGuardedMCPAnswerHandoff(t *testing.T) {
	for _, c := range []struct {
		name     string
		admit    bool
		writeErr error
	}{
		{"refused", false, nil},
		{"admitted", true, nil},
		{"admitted, the write fails", true, errors.New("runner gone")},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			g := &guardHandler{admit: c.admit}
			h.mcp = g
			h.m.Close()
			h.m = h.newManager()
			th := h.create(echoAgent())
			h.send(th.ID, "hello")
			h.waitIdle(th.ID, 1)
			// The hook reports what it saw on a channel: the test reads it
			// only once the hook has run (Sol, conductor-plus-c2a0d73).
			held := make(chan bool, 1)
			h.r.mu.Lock()
			h.r.onMCPResult = func(string, json.RawMessage) error {
				took, released := g.counts()
				held <- took == 1 && released == 0
				return c.writeErr
			}
			h.r.mu.Unlock()
			h.r.injectMCP(th.ID, "call-1", json.RawMessage(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"view_shared"}}`))
			var heldDuringWrite bool
			select {
			case heldDuringWrite = <-held:
			case <-time.After(5 * time.Second):
				t.Fatal("the answer was never written")
			}
			res := h.r.results()[0]
			took, released := g.counts()
			if !c.admit {
				if strings.Contains(string(res.payload), "SECRET-ANSWER") || !strings.Contains(string(res.payload), "access changed") {
					t.Fatalf("refused, it wrote: %s", res.payload)
				}
				if took != 0 || released != 0 {
					t.Fatalf("a refused guard held something: took %d released %d", took, released)
				}
				return
			}
			if !strings.Contains(string(res.payload), "SECRET-ANSWER") {
				t.Fatalf("admitted, it wrote: %s", res.payload)
			}
			if !heldDuringWrite {
				t.Fatal("the guard was not held through the runner write")
			}
			waitFor(t, "the guard released", func() bool { _, r := g.counts(); return r == 1 })
			time.Sleep(10 * time.Millisecond)
			if _, r := g.counts(); r != 1 {
				t.Fatalf("released %d times", r)
			}
		})
	}
}
