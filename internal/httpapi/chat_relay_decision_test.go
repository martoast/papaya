package httpapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

// askAndID puts a decision to the person and returns its waiting-list id
// ("decision:N") and its number.
func (f *chatFix) askAndID(cond agent.Thread, args map[string]any) (string, int64) {
	f.t.Helper()
	text, isErr := f.mcp(cond, "ask_alex", args)
	require.False(f.t, isErr, text)
	for _, it := range f.waiting(rootPhone) {
		if it.Kind == "decision" && it.Title == args["title"] {
			var n int64
			for _, r := range strings.TrimPrefix(it.ID, "decision:") {
				n = n*10 + int64(r-'0')
			}
			return it.ID, n
		}
	}
	f.t.Fatalf("decision %q not listed", args["title"])
	return "", 0
}

// An option the person picked alone, on a decision about a chat, is
// relayed verified to that chat once: never before they answer, never to
// another chat, never twice, never when they added words of their own,
// never for a decision about no chat, and never after a day.
func TestRelayDecisionPick(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	cond := func() agent.Thread { th, _ := f.mem.GetThread(context.Background(), condID); return th }
	builder := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "tester", "cwd": "/work/tester"})
	answer := func(id string, body map[string]string) {
		t.Helper()
		code, b, _ := f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+id+"/answer", body, "")
		require.Equalf(t, http.StatusNoContent, code, "%s", b)
	}
	relay := func(to string, n int64) (string, bool) {
		return f.mcp(cond(), "relay_approval", map[string]any{"to": to, "text": "Alex picked it: go ahead.", "decision": n})
	}

	id, n := f.askAndID(cond(), map[string]any{"title": "Deploy goals to main?", "options": []string{"Deploy", "Wait"}, "chat": "builder"})
	text, isErr := relay("builder", n)
	require.True(t, isErr, "relayed before the person answered: %s", text)

	answer(id, map[string]string{"option": "Deploy"})
	text, isErr = relay("tester", n)
	require.True(t, isErr, "relayed to a chat the decision is not about: %s", text)

	text, isErr = relay("builder", n)
	require.False(t, isErr, text)
	require.True(t, f.hubWrote(builder.ID, `Papaya verified decision, relayed by the Conductor`), "the verified header")
	require.True(t, f.hubWrote(builder.ID, `The question, in the Conductor's words as they saw it: \"Deploy goals to main?\"`), "the question, marked as the Conductor's")
	require.True(t, f.hubWrote(builder.ID, `The option they picked, alone, with nothing added: \"Deploy\"`), "the pick")
	require.True(t, f.hubWrote(builder.ID, `root@example.com answered`), "who picked it")

	text, isErr = relay("builder", n)
	require.True(t, isErr, "relayed twice: %s", text)
	require.Contains(t, text, "only once")

	// Words of their own added: the option alone is not theirs to relay.
	id2, n2 := f.askAndID(cond(), map[string]any{"title": "Restart the box?", "options": []string{"Yes", "No"}, "chat": "builder"})
	answer(id2, map[string]string{"option": "Yes", "text": "but only after 5pm"})
	_, isErr = relay("builder", n2)
	require.True(t, isErr, "relayed an option without the words they added")

	// A decision about no chat.
	id3, n3 := f.askAndID(cond(), map[string]any{"title": "Rename the repo?", "options": []string{"Yes"}})
	answer(id3, map[string]string{"option": "Yes"})
	_, isErr = relay("builder", n3)
	require.True(t, isErr, "relayed a decision about no chat")

	// Past a day.
	id4, n4 := f.askAndID(cond(), map[string]any{"title": "Ship the theme?", "options": []string{"Ship"}, "chat": "builder"})
	answer(id4, map[string]string{"option": "Ship"})
	f.clock.advance(25 * time.Hour)
	_, isErr = relay("builder", n4)
	require.True(t, isErr, "relayed a day after the answer")

	// The Conductor's own turn from the answer is still not quotable.
	text, isErr = f.mcp(cond(), "relay_approval", map[string]any{"to": "builder", "text": "go"})
	require.True(t, isErr, text)

	// Only the Conductor has the tool, decision or not.
	b, _ := f.mem.GetThread(context.Background(), builder.ID)
	_, isErr = f.mcp(b, "relay_approval", map[string]any{"to": "Conductor", "text": "x", "decision": n})
	require.True(t, isErr)
}

// A claim is single use and bound to its attempt: a second claim fails, an
// other attempt's release does nothing, its own release frees it again.
func TestDecisionGrantClaimAndRelease(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	builder := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	id, n := f.askAndID(cond, map[string]any{"title": "Go?", "options": []string{"Go"}, "chat": "builder"})
	code, body, _ := f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+id+"/answer", map[string]string{"option": "Go"}, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)

	ctx, now := context.Background(), f.clock.Now().UnixMilli()
	d, ok, err := f.mem.ClaimDecisionGrant(ctx, root, n, builder.ID, "a1", 0, now)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "Go", d.Chosen)
	_, ok, _ = f.mem.ClaimDecisionGrant(ctx, root, n, builder.ID, "a2", 0, now)
	require.False(t, ok, "claimed twice")
	require.NoError(t, f.mem.ReleaseDecisionGrant(ctx, root, n, "a2"))
	_, ok, _ = f.mem.ClaimDecisionGrant(ctx, root, n, builder.ID, "a3", 0, now)
	require.False(t, ok, "another attempt's release freed it")
	require.NoError(t, f.mem.ReleaseDecisionGrant(ctx, root, n, "a1"))
	_, ok, _ = f.mem.ClaimDecisionGrant(ctx, root, n, builder.ID, "a4", 0, now)
	require.True(t, ok, "its own release did not free it")
	_, ok, _ = f.mem.ClaimDecisionGrant(ctx, alice, n, builder.ID, "a5", 0, now)
	require.False(t, ok, "another owner claimed it")
}
