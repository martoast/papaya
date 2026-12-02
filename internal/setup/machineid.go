package setup

import "fmt"

// MachineID is the verified identity of a machine Papaya runs work on
// (docs/chat/12-review-resolutions.md T1). It is what the tailnet itself
// answered for the address Papaya actually connects to when it dials Host:
// the stable node id of that tailnet node, or, when the address is not a
// tailnet address at all, the mark NotTailnet (a plain SSH host, which can
// never be the node a request comes from). Names are never matched to decide
// it. A not-tailnet mark needs the SSH endpoint's own identity: the address
// the connection reached and the host key it presented.
//
// A record whose machine was later found answering differently (another
// node, another address, another host key) is Changed: it is quarantined
// again until an admin accepts the new identity.
type MachineID struct {
	// Host is the host as Papaya dials it, lower case, no trailing dot.
	Host       string `json:"host"`
	NodeID     string `json:"nodeId,omitempty"`
	NotTailnet bool   `json:"notTailnet,omitempty"`
	// Address is the address the dial reached; HostKey the SHA-256
	// fingerprint of the SSH host key it presented ("" when the handshake
	// gave none, allowed only for a tailnet node).
	Address string `json:"address,omitempty"`
	HostKey string `json:"hostKey,omitempty"`
	// Changed marks a record whose machine no longer answers as recorded.
	Changed bool `json:"changed,omitempty"`
	// VerifiedAt is when the identity was last confirmed, unix milliseconds;
	// FirstAt when it was first recorded.
	VerifiedAt int64 `json:"verifiedAt"`
	FirstAt    int64 `json:"firstAt"`
}

// MachineIDs returns a copy of the verified identities.
func (st *Store) MachineIDs() []MachineID {
	return st.Get().MachineIDs
}

// SetMachineID records m, replacing the entry for the same host. A record
// must say one of the two things: a node id, or not a tailnet node.
func (st *Store) SetMachineID(m MachineID) error {
	if m.Host == "" || (m.NodeID == "") == !m.NotTailnet {
		return fmt.Errorf("a machine identity needs a host and exactly one of a node id or notTailnet")
	}
	if m.NodeID != "" && !ValidNodeID(m.NodeID) {
		return fmt.Errorf("%q is not a tailnet node id", m.NodeID)
	}
	if m.NotTailnet && (m.Address == "" || m.HostKey == "") {
		return fmt.Errorf("a machine outside the tailnet is identified by its address and SSH host key")
	}
	return st.Update(func(s *Settings) {
		for i := range s.MachineIDs {
			if s.MachineIDs[i].Host == m.Host {
				if s.MachineIDs[i].FirstAt != 0 && s.MachineIDs[i].SameEndpoint(m) {
					m.FirstAt = s.MachineIDs[i].FirstAt
				}
				s.MachineIDs[i] = m
				return
			}
		}
		s.MachineIDs = append(s.MachineIDs, m)
	})
}

// SameEndpoint reports whether m answers as o was recorded: the same node, or
// the same plain endpoint (address and host key). A tailnet record whose
// host key was not captured on one side is compared by node and address.
func (o MachineID) SameEndpoint(m MachineID) bool {
	if o.NodeID != m.NodeID || o.NotTailnet != m.NotTailnet || o.Address != m.Address {
		return false
	}
	if o.NotTailnet || (o.HostKey != "" && m.HostKey != "") {
		return o.HostKey == m.HostKey
	}
	return true
}
