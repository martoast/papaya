package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/voice"
)

// What the GPT-Live training recommends, on the hub's side: the call opens
// knowing the status and greets; a spoken request reaches the Conductor
// with the call so far; a claim that something was done, unconfirmed by the
// backend, is corrected.
func TestVoiceCallFollowsTheGPTLiveTraining(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	code, _ := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	call := fv.last()

	// Opening: the status and a greeting, handed over after the call's
	// authority was confirmed (not in the session request); the checks and
	// the four-part prompt.
	require.Empty(t, call.opts.Context)
	require.Empty(t, call.opts.Opening)
	require.Eventually(t, func() bool { return knownWith(call, "Status of the person's sessions") }, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { return instructedWith(call, "Greet the person now") }, 5*time.Second, 10*time.Millisecond)
	require.Len(t, call.opts.Checks, 2)
	require.Equal(t, "ends_call", call.opts.Checks[0].Name)
	require.True(t, call.opts.Checks[0].OnPerson)
	require.Equal(t, "claims_done", call.opts.Checks[1].Name)
	for _, part := range []string{"Listening:", "Interruptions:", "Delegation:", "Confirmation:"} {
		require.Contains(t, call.opts.Instructions, part)
	}

	// An unconfirmed claim is corrected; an unlikely one is not.
	call.events <- voice.Event{Kind: voice.EventCheck, Check: "claims_done", Probability: 0.4}
	call.events <- voice.Event{Kind: voice.EventCheck, Check: "claims_done", Probability: 0.93}
	// One claim arrives as several checked deltas: corrected once.
	call.events <- voice.Event{Kind: voice.EventCheck, Check: "claims_done", Probability: 0.95}
	call.events <- voice.Event{Kind: voice.EventCheck, Check: "claims_done", Probability: 0.96}
	corrections := func() int {
		n := 0
		for _, i := range call.instructions() {
			if strings.Contains(i, "has not confirmed it") {
				n++
			}
		}
		return n
	}
	require.Eventually(t, func() bool { return corrections() == 1 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, 1, corrections(), "corrected more than once for one claim")

	// A request with the call so far.
	said := "Voice: Hi Alex, the builder is still working.\nPerson: Stop it and run the tests instead."
	call.events <- voice.Event{Kind: voice.EventDelegate, Delegation: "d1", Text: "Stop it and run the tests instead.", Context: said}
	runs := f.waitVoiceRun(cond.ID, 1)
	require.Equal(t, agent.OriginVoice, runs[0].Origin)
	items, _, err := f.mem.ListItems(context.Background(), cond.ID, 0, "")
	require.NoError(t, err)
	var text string
	for _, it := range items {
		if it.Type == agent.ItemUserMessage {
			var um agent.UserMessage
			require.NoError(t, json.Unmarshal(it.Payload, &um))
			text = um.Text
		}
	}
	require.Equal(t, "Stop it and run the tests instead.", text, "only the person's words; the voice's own lines are not part of the command")

	// The page is told what the Conductor is doing for the call.
	act := frameMap(t, w.until(func(fr frame) bool { return fr.Type == "voice.activity" }))
	require.Equal(t, "working", act["kind"])
	require.Contains(t, act["text"], "Sent to the Conductor")
	act = frameMap(t, w.until(func(fr frame) bool { return fr.Type == "voice.activity" }))
	require.Equal(t, "done", act["kind"])

	// Once the backend confirmed (sent, answered), a claim stands.
	require.Eventually(t, func() bool { return spokenWith(call, "d1|Sent to the Conductor") }, 5*time.Second, 10*time.Millisecond)
	call.events <- voice.Event{Kind: voice.EventCheck, Check: "claims_done", Probability: 0.95}
	call.events <- voice.Event{Kind: voice.EventCaption, Who: voice.WhoYou, Text: "ok", Final: true} // a later event: the check was handled
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, 1, corrections(), "a confirmed claim was corrected")
}
