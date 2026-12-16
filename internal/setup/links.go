package setup

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Linked Papayas (internal/httpapi/federation.go): two separate Papaya hubs
// whose admins each added the other let their agents message each other.
// This file keeps the admin's side of a link: where the other hub is, whose
// it is, the short name agents use for it, and the tailnet node that answered
// for it the first time (pinned, as Papaya pins machines).

// Link is one linked Papaya, as this hub's admin added it.
type Link struct {
	ID string `json:"id"`
	// URL is the other hub's address, https://<host>.ts.net, with no path.
	URL string `json:"url"`
	// Label is the short name agents write after "@" (name@label) and the
	// header of a message from that hub names. It is this admin's word for
	// the other hub, never anything the other hub sends.
	Label string `json:"label"`
	// Owner is the tailnet login the other hub's node must belong to.
	Owner string `json:"owner"`
	// NodeID is the other hub's tailnet node, pinned on the first contact
	// that matched Owner and the URL's host; afterwards only that node is
	// this link, whatever name it claims.
	NodeID   string `json:"nodeId,omitempty"`
	PinnedAt int64  `json:"pinnedAt,omitempty"`
	// ConfirmedAt is when this hub first saw the link mutual (its hello
	// admitted by the other side, or the other side's hello admitted here):
	// only then is it in use. Zero means one-sided as far as this hub knows.
	ConfirmedAt int64 `json:"confirmedAt,omitempty"`
	// ReachTeam lets the other hub's agents message this hub's team
	// members' chats as well, and lets members' agents message out. Off,
	// only the hub's admins' chats take part.
	ReachTeam bool   `json:"reachTeam,omitempty"`
	AddedBy   string `json:"addedBy"`
	AddedAt   int64  `json:"addedAt"`
}

// Host is the link's host name, lower case.
func (l Link) Host() string {
	u, err := url.Parse(l.URL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// MaxLinks bounds the links one hub keeps.
const MaxLinks = 16

// ErrInvalidLink: a link that cannot be saved.
var ErrInvalidLink = errors.New("invalid link")

// NormalizeLinkURL checks a linked hub's address and returns it in its one
// stored form, https://host[:port]. Only a tailnet name (*.ts.net) over
// HTTPS is taken: the node answering must be the one the tailnet names
// there, and nothing else is ever dialled.
func NormalizeLinkURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("%w: the address is https://<name>.ts.net, nothing after it", ErrInvalidLink)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if !strings.HasSuffix(host, ".ts.net") || strings.Count(host, ".") < 3 || len(host) > 200 {
		return "", fmt.Errorf("%w: the address must be the other Papaya's full tailnet name, like https://papaya.tail1234.ts.net", ErrInvalidLink)
	}
	for _, r := range host {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
			return "", fmt.Errorf("%w: %q is not a tailnet name", ErrInvalidLink, host)
		}
	}
	out := "https://" + host
	if p := u.Port(); p != "" && p != "443" {
		out += ":" + p
	}
	return out, nil
}

// ValidLinkLabel reports whether s can be a link's short name: 1 to 32
// lower-case letters, digits or '-', starting with a letter or digit.
func ValidLinkLabel(s string) bool {
	if s == "" || len(s) > 32 || s[0] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// validLogin is a tailnet login as a link expects it: no spaces, no control
// characters, bounded, and not a tag (a tagged node belongs to no person,
// and a link is between two people's hubs).
func validLogin(s string) bool {
	if s == "" || len(s) > 200 || strings.HasPrefix(s, "tag:") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= 0x20 || r == 0x7f })
}

// Links returns a copy of the links.
func (st *Store) Links() []Link {
	return st.Get().Links
}

// Link returns the link with this id.
func (st *Store) Link(id string) (Link, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, l := range st.s.Links {
		if l.ID == id {
			return l, true
		}
	}
	return Link{}, false
}

// AddLink validates l and saves it as a new link. Its URL, label and owner
// are checked here; the id, who added it and when are the caller's.
func (st *Store) AddLink(l Link) (Link, error) {
	u, err := NormalizeLinkURL(l.URL)
	if err != nil {
		return Link{}, err
	}
	l.URL = u
	l.Label = strings.ToLower(strings.TrimSpace(l.Label))
	if l.Label == "" {
		l.Label, _, _ = strings.Cut(l.Host(), ".")
	}
	if !ValidLinkLabel(l.Label) {
		return Link{}, fmt.Errorf("%w: a short name is 1 to 32 lower-case letters, digits or '-'", ErrInvalidLink)
	}
	l.Owner = strings.TrimSpace(l.Owner)
	if !validLogin(l.Owner) {
		return Link{}, fmt.Errorf("%w: the owner is the other Papaya's tailnet login, like someone@example.com", ErrInvalidLink)
	}
	if l.ID == "" || !ValidNodeID(l.ID) {
		return Link{}, fmt.Errorf("%w: no id", ErrInvalidLink)
	}
	l.NodeID, l.PinnedAt, l.ConfirmedAt = "", 0, 0
	err = st.update(func(s *Settings) error {
		if len(s.Links) >= MaxLinks {
			return fmt.Errorf("%w: at most %d linked Papayas", ErrInvalidLink, MaxLinks)
		}
		for _, o := range s.Links {
			if o.Label == l.Label {
				return fmt.Errorf("%w: another link is already called %q", ErrInvalidLink, l.Label)
			}
			if o.URL == l.URL {
				return fmt.Errorf("%w: %s is linked already", ErrInvalidLink, l.URL)
			}
		}
		s.Links = append(s.Links, l)
		return nil
	})
	return l, err
}

// RemoveLink removes the link with this id and returns it.
func (st *Store) RemoveLink(id string) (Link, bool, error) {
	var gone Link
	found := false
	err := st.update(func(s *Settings) error {
		keep := s.Links[:0]
		for _, l := range s.Links {
			if l.ID == id {
				gone, found = l, true
				continue
			}
			keep = append(keep, l)
		}
		s.Links = keep
		if len(s.Links) == 0 {
			s.Links = nil
		}
		return nil
	})
	return gone, found && err == nil, err
}

// ErrLinkPinned: the link is pinned to another node.
var ErrLinkPinned = errors.New("the link is pinned to another node")

// PinLink records node as the link's node when none is pinned yet; a link
// pinned to node already is left as it is, and one pinned to another node
// is refused (the caller must refuse the contact).
func (st *Store) PinLink(id, node string, at int64) error {
	if !ValidNodeID(node) {
		return fmt.Errorf("%w: %q is not a node id", ErrInvalidLink, node)
	}
	err := st.update(func(s *Settings) error {
		for i := range s.Links {
			if s.Links[i].ID != id {
				continue
			}
			switch s.Links[i].NodeID {
			case node:
				return errUnchanged
			case "":
				s.Links[i].NodeID, s.Links[i].PinnedAt = node, at
				return nil
			}
			return ErrLinkPinned
		}
		return fmt.Errorf("%w: no such link", ErrInvalidLink)
	})
	if errors.Is(err, errUnchanged) {
		return nil
	}
	return err
}

// errUnchanged ends an update that would change nothing, so the settings
// file is not rewritten for it.
var errUnchanged = errors.New("unchanged")

// SetLinkConfirmed records that the other side admits this hub (at, when
// this hub first saw it), or that it no longer does (at 0). Only a change
// is written: a hello that finds what was known already rewrites nothing.
func (st *Store) SetLinkConfirmed(id string, at int64) error {
	err := st.update(func(s *Settings) error {
		for i := range s.Links {
			if s.Links[i].ID == id {
				if (at == 0) == (s.Links[i].ConfirmedAt == 0) {
					return errUnchanged
				}
				s.Links[i].ConfirmedAt = at
				return nil
			}
		}
		return errUnchanged
	})
	if errors.Is(err, errUnchanged) {
		return nil
	}
	return err
}

// SetLinkReachTeam sets whether team members' chats take part in the link.
func (st *Store) SetLinkReachTeam(id string, on bool) (Link, error) {
	var out Link
	err := st.update(func(s *Settings) error {
		for i := range s.Links {
			if s.Links[i].ID == id {
				s.Links[i].ReachTeam = on
				out = s.Links[i]
				return nil
			}
		}
		return fmt.Errorf("%w: no such link", ErrInvalidLink)
	})
	return out, err
}
