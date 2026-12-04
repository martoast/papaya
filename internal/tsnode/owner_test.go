package tsnode

import (
	"testing"

	"github.com/stretchr/testify/require"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/views"
)

// The status settles the owner when it names the node's user or shows tags;
// before the node's own entry or its user profile has arrived it does not.
func TestOwnerKnown(t *testing.T) {
	owner, known := OwnerKnown(nil)
	require.False(t, known)
	require.Equal(t, "", owner)
	owner, known = OwnerKnown(&ipnstate.Status{})
	require.False(t, known, "no self node yet")
	require.Equal(t, "", owner)

	st := &ipnstate.Status{Self: &ipnstate.PeerStatus{UserID: 7}}
	owner, known = OwnerKnown(st)
	require.False(t, known, "the user profile has not arrived")
	require.Equal(t, "", owner)

	st.User = map[tailcfg.UserID]tailcfg.UserProfile{7: {LoginName: "alice@example.com"}}
	owner, known = OwnerKnown(st)
	require.True(t, known)
	require.Equal(t, "alice@example.com", owner)

	tags := views.SliceOf([]string{"tag:server"})
	st.Self.Tags = &tags
	owner, known = OwnerKnown(st)
	require.True(t, known, "a tagged node belongs to no person, for good")
	require.Equal(t, "", owner)
}
