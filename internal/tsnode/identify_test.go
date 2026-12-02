package tsnode

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"
)

type whoFunc func(addr string) (*apitype.WhoIsResponse, error)

func (f whoFunc) WhoIs(_ context.Context, addr string) (*apitype.WhoIsResponse, error) {
	return f(addr)
}

// The identity of a machine is the tailnet's answer for the address the
// connection reached, never a name.
func TestAHostIsIdentifiedByTheAddressItWasDialledAt(t *testing.T) {
	ctx := context.Background()
	asked := ""
	who := whoFunc(func(addr string) (*apitype.WhoIsResponse, error) {
		asked = addr
		if addr == "100.64.0.9:22" {
			return nil, errors.New("no such peer")
		}
		return &apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: "nBox", Name: "anything.example."}}, nil
	})
	id, err := identifyAddr(ctx, who, "100.64.0.5:22", "SHA256:k")
	require.NoError(t, err)
	require.Equal(t, HostIdentity{Tailnet: true, NodeID: "nBox", Address: "100.64.0.5:22", HostKey: "SHA256:k"}, id)
	require.Equal(t, "100.64.0.5:22", asked, "the WhoIs is of the dialled address")

	id, err = identifyAddr(ctx, who, "[fd7a:115c:a1e0::5]:22", "")
	require.NoError(t, err)
	require.True(t, id.Tailnet)

	asked = ""
	id, err = identifyAddr(ctx, who, "192.168.1.20:22", "SHA256:lan")
	require.NoError(t, err)
	require.Equal(t, HostIdentity{Address: "192.168.1.20:22", HostKey: "SHA256:lan"}, id, "a plain host is pinned by its endpoint")
	require.Empty(t, asked, "and the tailnet is not asked about it")
	_, err = identifyAddr(ctx, who, "192.168.1.20:22", "")
	require.Error(t, err, "a plain host with no host key cannot be classified")

	_, err = identifyAddr(ctx, who, "100.64.0.9:22", "")
	require.Error(t, err, "a tailnet address the tailnet cannot name is not verified")
	_, err = identifyAddr(ctx, whoFunc(func(string) (*apitype.WhoIsResponse, error) {
		return &apitype.WhoIsResponse{Node: &tailcfg.Node{}}, nil
	}), "100.64.0.5:22", "")
	require.Error(t, err)
	_, err = identifyAddr(ctx, who, "box:22", "")
	require.Error(t, err)
}
