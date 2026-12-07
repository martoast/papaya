package httpapi

// What makes the Conductor's voice call feel like an assistant that is
// there with you (Alex: "I want it to feel like Jarvis"):
//
//   - it speaks up by itself when an agent finishes, stops, or starts
//     waiting on the person (watched every few seconds during a call);
//   - it opens with what changed since the person's last call;
//   - it knows which chat the person has open on screen, so "this one"
//     means something;
//   - a personality: calm, brief, anticipates the next step.
//
// Only status fields reach the voice provider (names, states), as before:
// what an agent wrote stays with the Conductor.

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/agent"
)

// voiceWatchEvery is how often a call looks at the agents and at what the
// person has on screen (a variable for tests).
var voiceWatchEvery = 5 * time.Second

// voicePersona is added to the voice model's instructions.
const voicePersona = `

Personality: a capable, unflappable assistant, like a trusted chief of staff. Calm and warm, a dry wit used sparingly. Anticipate: when something finishes or needs the person, say so first, then offer the obvious next step in one short line. Never chatter: if there's nothing worth saying, say nothing.

Updates: when you're told to tell the person something now, say it briefly at the next natural pause, without interrupting them.`

// voiceReadout reports whether owner opted in to the voice knowing what
// their agents last said: PAPAYA_VOICE_READOUT lists the logins that did
// (comma-separated). Off for everyone else, per person, as Sol's review
// requires (an explicit opt-in, not a hub-wide switch).
func voiceReadout(owner string) bool {
	for _, l := range strings.Split(os.Getenv("PAPAYA_VOICE_READOUT"), ",") {
		if l = strings.TrimSpace(l); l != "" && strings.EqualFold(l, owner) {
			return true
		}
	}
	return false
}

// voiceName is what the voice calls the person, when set
// (PAPAYA_VOICE_NAME, e.g. "Alex" or "sir").
func voiceName() string { return strings.TrimSpace(os.Getenv("PAPAYA_VOICE_NAME")) }

// voiceAgentStates are the owner's agents and their states, the Conductor
// itself left out.
func (s *Server) voiceAgentStates(ctx context.Context, owner, conductorID string) map[string]string {
	list, err := peerBackend{s: s}.List(ctx, agent.Thread{ID: conductorID, Owner: owner, Conductor: true})
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, a := range list {
		if a.Self || a.Name == "" {
			continue
		}
		out[a.Name] = a.State
	}
	return out
}

// voiceChanges says what changed between two looks at the agents, in a few
// words each, most important first: waiting on the person, stopped,
// turn ended (not "finished": the words say whether the task is done),
// started.
func voiceChanges(old, cur map[string]string) []string {
	type change struct {
		rank int
		text string
	}
	var cs []change
	for name, st := range cur {
		was, existed := old[name]
		switch {
		case existed && was == st:
		case st == "needs-you":
			cs = append(cs, change{0, name + " is waiting on you"})
		case st == "failed" || st == "limited":
			cs = append(cs, change{1, fmt.Sprintf("%s stopped (%s)", name, st)})
		case existed && was == "working" && st != "working":
			cs = append(cs, change{2, name + " ended its turn"})
		case st == "working" && (!existed || was != "working"):
			cs = append(cs, change{3, name + " started working"})
		}
	}
	for name := range old {
		if _, ok := cur[name]; !ok {
			cs = append(cs, change{4, name + " was closed"})
		}
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].rank != cs[j].rank {
			return cs[i].rank < cs[j].rank
		}
		return cs[i].text < cs[j].text
	})
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.text
	}
	return out
}

// voiceInterrupting keeps the changes worth speaking up for mid-call: an
// agent waiting on the person, stopped, or finished. One that started or
// was closed waits for the next briefing (Jarvis does not chatter).
func voiceInterrupting(ch []string) []string {
	var out []string
	for _, c := range ch {
		if strings.HasSuffix(c, " started working") || strings.HasSuffix(c, " was closed") {
			continue
		}
		out = append(out, c)
	}
	return out
}

// voiceLastCalls is, per owner, how the agents stood when their last call
// ended (for the next call's "since your last call").
var voiceLastCalls = struct {
	sync.Mutex
	m map[string]voiceLastCall
}{m: map[string]voiceLastCall{}}

type voiceLastCall struct {
	at     time.Time
	states map[string]string
	// asked are the person's last spoken requests, newest last.
	asked []voiceAsk
}

type voiceAsk struct {
	at   time.Time
	text string
}

// voiceAskedKeep is how many spoken requests are remembered per person.
const voiceAskedKeep = 6

// voiceRememberAsk keeps a spoken request for the next calls' context (the
// person's own words; "the thing I asked this morning" means it).
func voiceRememberAsk(owner, text string) {
	voiceLastCalls.Lock()
	defer voiceLastCalls.Unlock()
	l := voiceLastCalls.m[owner]
	l.asked = append(l.asked, voiceAsk{at: time.Now(), text: clipRunes(text, 200)})
	if len(l.asked) > voiceAskedKeep {
		l.asked = l.asked[len(l.asked)-voiceAskedKeep:]
	}
	voiceLastCalls.m[owner] = l
}

// voiceAskedLine is the person's recent spoken requests, for a new call.
func voiceAskedLine(owner string) string {
	voiceLastCalls.Lock()
	asked := append([]voiceAsk(nil), voiceLastCalls.m[owner].asked...)
	voiceLastCalls.Unlock()
	if len(asked) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("What the person asked on recent calls (the Conductor has the outcome):")
	for _, a := range asked {
		fmt.Fprintf(&b, "\n- %s: %q", a.at.Format("Mon 15:04"), a.text)
	}
	return b.String()
}

// voiceBriefing is what changed since owner's last call, for the opening
// context; "" when there was none or nothing changed.
func voiceBriefing(owner string, now map[string]string) string {
	voiceLastCalls.Lock()
	last, ok := voiceLastCalls.m[owner]
	voiceLastCalls.Unlock()
	if !ok {
		return ""
	}
	if last.states == nil {
		return ""
	}
	ch := voiceChanges(last.states, now)
	if len(ch) == 0 {
		return "Nothing has changed since the person's last call (at " + last.at.Format("15:04") + ")."
	}
	return "Since the person's last call (at " + last.at.Format("15:04") + "): " + strings.Join(ch, "; ") + "."
}

func voiceRememberCall(owner string, states map[string]string) {
	if states == nil {
		return
	}
	voiceLastCalls.Lock()
	l := voiceLastCalls.m[owner]
	l.at, l.states = time.Now(), states
	voiceLastCalls.m[owner] = l
	voiceLastCalls.Unlock()
}

// voiceFocus is the chat the call's device last opened, "" when none.
func (s *Server) voiceFocus(vc *voiceCall) string {
	c := s.chat
	c.sockMu.Lock()
	defer c.sockMu.Unlock()
	best, bestAt := "", int64(0)
	for k := range c.open {
		if !vc.sameSession(k.facts, k.token) {
			continue
		}
		if f, ok := k.focus.Load().(focusMark); ok && f.at > bestAt {
			best, bestAt = f.threadID, f.at
		}
	}
	return best
}

// focusMark is the chat a socket last opened, and when.
type focusMark struct {
	threadID string
	at       int64
}

// voiceFocusLine tells the voice model which chat is on screen.
func (s *Server) voiceFocusLine(ctx context.Context, vc *voiceCall, threadID string) string {
	if threadID == "" || threadID == vc.threadID {
		return ""
	}
	t, err := s.chat.opts.Store.GetThread(ctx, threadID)
	if err != nil || t.Owner != vc.owner {
		return ""
	}
	return "The person has the chat " + voiceAgentName(t) + " open on screen now: \"this\" or \"this one\" means it."
}

func voiceAgentName(t agent.Thread) string {
	if t.Name != "" {
		return t.Name
	}
	return or(t.Title, "untitled")
}

// voiceWatch is one look during a call: what changed among the agents is
// told now; a new chat on screen is made known.
func (s *Server) voiceWatch(vc *voiceCall) {
	cur := s.voiceAgentStates(vc.ctx, vc.owner, vc.threadID)
	if cur != nil {
		vc.mu.Lock()
		old := vc.states
		vc.states = cur
		vc.mu.Unlock()
		if old != nil {
			if ch := voiceInterrupting(voiceChanges(old, cur)); len(ch) > 0 {
				// A directive, not commentary: commentary answers a
				// delegation, and none asked for this.
				s.voiceHandoff(vc, func(ctx context.Context) error {
					return vc.call.Instruct(ctx, "Tell the person now, briefly, at the next natural pause: "+strings.Join(ch, "; ")+".")
				})
			}
		}
	}
	if f := s.voiceFocus(vc); f != vc.focus {
		vc.focus = f
		if line := s.voiceFocusLine(vc.ctx, vc, f); line != "" {
			s.voiceKnow(vc, "", line)
		}
	}
}
