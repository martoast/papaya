package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
)

// The built-in account resolver resolves nothing, and says so.
func TestTheBuiltInAccountResolverRefuses(t *testing.T) {
	uid, err := unresolvedAccounts{}.EffectiveUser(context.Background(), &TargetConn{Target: "node:n1", Host: "box", User: "dev"})
	require.Empty(t, uid)
	require.EqualError(t, err, "cannot resolve the account on box yet")
}

// Only a turn a person started by typing may type into a terminal tab; a
// voice turn, a turn another agent started (possibly from a call, hops
// back), or one the agent began itself may not (Sol's review, 2026-12-06).
// When the turn cannot be read, it is blocked (fail closed).
func TestOnlyPersonTurnsTypeIntoTabs(t *testing.T) {
	runs := map[string]agent.Run{
		"r_voice": {Origin: agent.OriginVoice}, "r_typed": {Origin: agent.OriginHuman},
		"r_agent": {Origin: agent.OriginAgent}, "r_self": {Origin: agent.OriginSelf},
	}
	get := func(id string) (agent.Run, error) {
		r, ok := runs[id]
		if !ok {
			return agent.Run{}, errors.New("no such run")
		}
		return r, nil
	}
	cases := []struct {
		name string
		me   agent.Thread
		want bool
	}{
		{"typed turn", agent.Thread{ActiveRunID: "r_typed"}, false},
		{"typed Conductor turn", agent.Thread{Conductor: true, ActiveRunID: "r_typed"}, false},
		{"voice turn (Alex, 2026-12-06)", agent.Thread{Conductor: true, ActiveRunID: "r_voice"}, false},
		{"delegated by another agent", agent.Thread{ActiveRunID: "r_agent"}, true},
		{"begun by the agent itself", agent.Thread{ActiveRunID: "r_self"}, true},
		{"unreadable turn", agent.Thread{ActiveRunID: "r_gone"}, true},
		{"no turn", agent.Thread{}, true},
	}
	for _, c := range cases {
		if got := tabTypingBlockedFor(c.me, get); got != c.want {
			t.Errorf("%s: blocked = %v, want %v", c.name, got, c.want)
		}
	}
}

// The Conductor starts a new chat only in a turn the person started (typed or
// spoken): after an agent's report, a notice, or its own turn it must propose
// and ask (Alex, 2026-12-07). Other chats are not limited by this.
func TestConductorStartsChatsOnlyWhenThePersonAsks(t *testing.T) {
	runs := map[string]agent.Run{
		"r_voice": {Origin: agent.OriginVoice}, "r_typed": {Origin: agent.OriginHuman},
		"r_agent": {Origin: agent.OriginAgent}, "r_self": {Origin: agent.OriginSelf},
	}
	get := func(id string) (agent.Run, error) {
		r, ok := runs[id]
		if !ok {
			return agent.Run{}, errors.New("no such run")
		}
		return r, nil
	}
	cases := []struct {
		name string
		me   agent.Thread
		want bool
	}{
		{"Conductor, typed turn", agent.Thread{Conductor: true, ActiveRunID: "r_typed"}, true},
		{"Conductor, spoken turn", agent.Thread{Conductor: true, ActiveRunID: "r_voice"}, true},
		{"Conductor, an agent's report", agent.Thread{Conductor: true, ActiveRunID: "r_agent"}, false},
		{"Conductor, its own turn", agent.Thread{Conductor: true, ActiveRunID: "r_self"}, false},
		{"Conductor, unreadable turn", agent.Thread{Conductor: true, ActiveRunID: "r_gone"}, false},
		{"ordinary chat, an agent's request", agent.Thread{ActiveRunID: "r_agent"}, true},
	}
	for _, c := range cases {
		if got := conductorMayStartFor(c.me, get); got != c.want {
			t.Errorf("%s: may start = %v, want %v", c.name, got, c.want)
		}
	}
}
