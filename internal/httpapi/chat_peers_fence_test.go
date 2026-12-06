package httpapi_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
)

// An agent's message is fenced like a person's (reviews/peers-integ2.md
// finding 2): a policy change (here the owner losing the target's machine)
// that lands between the decision and the commit refuses the commit.
func TestAPeerSendDoesNotCrossAPolicyChange(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	rootS := f.bootstrap()
	aliceS := f.person(alicePhone)
	src := f.createThread(alicePhone, aliceS, map[string]string{"machine": "spare", "name": "src"})
	dst := f.createThread(alicePhone, aliceS, map[string]string{"machine": "spare", "name": "dst", "cwd": "/work/dst"})

	held := newGateOnce()
	release := held.releaseOnTestEnd(t)
	httpapi.SetCommitGateWait(f.chat, held.pass)
	held.armed.Store(true)
	type res struct {
		txt   string
		isErr bool
	}
	out := make(chan res, 1)
	go func() {
		txt, isErr := f.mcp(src, "send_message", map[string]any{"to": "dst", "text": "go"})
		out <- res{txt, isErr}
	}()
	<-held.entered
	code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{
		{Login: alice, Machines: []string{"box"}}, {Login: bob, Machines: []string{"bobbox"}}}}, rootS)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	release()
	r := <-out
	require.True(t, r.isErr, "the send crossed the policy change: %s", r.txt)
	require.Empty(t, f.runsOf(dst.ID))
}
