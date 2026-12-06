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

// A Conductor turn started by a voice call never types into a terminal tab
// (Sol's review, 2026-12-06); a typed turn, or another chat, may. When the
// turn cannot be read, it is treated as voice (fail closed).
func TestVoiceTurnsCannotTypeIntoTabs(t *testing.T) {
	runs := map[string]agent.Run{"r_voice": {ID: "r_voice", Origin: agent.OriginVoice}, "r_typed": {ID: "r_typed", Origin: agent.OriginHuman}}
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
		{"voice turn", agent.Thread{Conductor: true, ActiveRunID: "r_voice"}, true},
		{"typed turn", agent.Thread{Conductor: true, ActiveRunID: "r_typed"}, false},
		{"unreadable turn", agent.Thread{Conductor: true, ActiveRunID: "r_gone"}, true},
		{"no turn", agent.Thread{Conductor: true}, true},
		{"not a Conductor", agent.Thread{ActiveRunID: "r_voice"}, false},
	}
	for _, c := range cases {
		if got := voiceTurnOf(c.me, get); got != c.want {
			t.Errorf("%s: voiceTurnOf = %v, want %v", c.name, got, c.want)
		}
	}
}
