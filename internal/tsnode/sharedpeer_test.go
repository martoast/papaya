package tsnode

import (
	"net/netip"
	"testing"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
)

func peer(dns string, ip string) *ipnstate.PeerStatus {
	return &ipnstate.PeerStatus{DNSName: dns, TailscaleIPs: []netip.Addr{netip.MustParseAddr(ip)}}
}

func status(peers ...*ipnstate.PeerStatus) *ipnstate.Status {
	st := &ipnstate.Status{MagicDNSSuffix: "tail61505e.ts.net", Peer: map[key.NodePublic]*ipnstate.PeerStatus{}}
	for _, p := range peers {
		st.Peer[key.NewNode().Public()] = p
	}
	return st
}

func TestSharedPeerAddr(t *testing.T) {
	st := status(
		peer("omarchy.tail61505e.ts.net.", "100.97.166.59"),
		peer("ariosto.tailf67c81.ts.net.", "100.126.231.8"),
		peer("dup.taila.ts.net.", "100.1.1.1"),
		peer("dup.tailb.ts.net.", "100.1.1.2"),
		peer("omarchy.tailf67c81.ts.net.", "100.9.9.9"),
	)
	cases := []struct {
		host string
		want string
	}{
		{"ariosto", "100.126.231.8"}, // a shared-in machine, by its short name
		{"ARIOSTO", "100.126.231.8"},
		{"omarchy", ""},  // ours wins over a shared machine with the same name
		{"dup", ""},      // two shared machines: ambiguous, leave it to the resolver
		{"nobody", ""},   // unknown
		{"ariosto.tailf67c81.ts.net", ""}, // a full name resolves on its own
		{"100.126.231.8", ""},
	}
	for _, c := range cases {
		got, ok := SharedPeerAddr(c.host, st)
		if c.want == "" {
			if ok {
				t.Errorf("%s: got %v, want no rewrite", c.host, got)
			}
			continue
		}
		if !ok || got.String() != c.want {
			t.Errorf("%s: got %v %v, want %s", c.host, got, ok, c.want)
		}
	}
}
