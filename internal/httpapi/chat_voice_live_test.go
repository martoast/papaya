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
	code, _ := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	call := fv.last()

	// Opening: the status, a greeting, the claim check; four-part prompt.
	require.NotEmpty(t, call.opts.Context)
	require.Contains(t, call.opts.Opening, "Greet the person now")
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
	require.Eventually(t, func() bool { return len(call.instructions()) == 1 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	require.Len(t, call.instructions(), 1, "corrected more than once for one claim")
	require.Contains(t, call.instructions()[0], "has not confirmed it")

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
	require.True(t, strings.HasPrefix(text, "Stop it and run the tests instead.\n\n[The voice call so far"), "%q", text)
	require.Contains(t, text, "Voice: Hi Alex, the builder is still working.")

	// Once the backend confirmed (sent, answered), a claim stands.
	require.Eventually(t, func() bool { return spokenWith(call, "d1|Sent to the Conductor") }, 5*time.Second, 10*time.Millisecond)
	call.events <- voice.Event{Kind: voice.EventCheck, Check: "claims_done", Probability: 0.95}
	call.events <- voice.Event{Kind: voice.EventCaption, Who: voice.WhoYou, Text: "ok", Final: true} // a later event: the check was handled
	time.Sleep(200 * time.Millisecond)
	require.Len(t, call.instructions(), 1, "a confirmed claim was corrected")
}
