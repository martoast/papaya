// Package setup keeps the choices made in papaya's first-run setup screen:
// which machines to use, which account to log in as on each, and whether setup
// has been finished.
//
// The file lives in papaya's state directory next to the tailnet identity, so a
// restart or an upgrade keeps it. Environment settings still win wherever they
// overlap, which keeps every existing configuration working unchanged.
package setup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Methods a machine can let papaya in by.
const (
	// MethodTailscale is Tailscale SSH: the tailnet identity is the credential,
	// so nothing has to be copied onto the machine except one setting.
	MethodTailscale = "tailscale"
	// MethodKey is papaya's own SSH key, added to the machine's
	// authorized_keys, for machines that run their own SSH server.
	MethodKey = "key"
)

// Machine is one machine chosen in the setup screen.
type Machine struct {
	Name   string `json:"name"`
	FQDN   string `json:"fqdn,omitempty"`
	User   string `json:"user,omitempty"`
	Method string `json:"method,omitempty"`
	// Ready is set once a test connection has succeeded.
	Ready bool `json:"ready,omitempty"`
}

// Settings is everything the setup screen saves.
type Settings struct {
	Version  int       `json:"version"`
	Complete bool      `json:"complete"`
	Machines []Machine `json:"machines,omitempty"`
	// Seen lists every tailnet machine the owner has been shown, so a machine
	// that joins later can be pointed out as new.
	Seen []string `json:"seen,omitempty"`
	// Team is the people, besides the admin, who may use this papaya, each
	// limited to their own machines. Empty means papaya behaves exactly as it
	// always has: only the configured users, with full access.
	Team []Member `json:"team,omitempty"`
	// Devices are the tailnet nodes enrolled as a person's own devices for
	// chat: only a request from one of them can ever approve what an agent
	// asks (docs/chat/12-review-resolutions.md T1). Empty means none is.
	Devices []Device `json:"devices,omitempty"`
	// Bootstrap records how the first device may be, or was, enrolled
	// (bootstrap.go). Nil on an install that never enrolled one.
	Bootstrap *Bootstrap `json:"bootstrap,omitempty"`
	// MachineIDs are the verified identities of the machines Papaya runs work
	// on, by the host as Papaya dials it (machineid.go).
	MachineIDs []MachineID `json:"machineIds,omitempty"`
	// ChatMachines are the configured machines (by Machine.Name) chat may
	// run on, as the admin selected them; ChatMachinesChosen says a
	// selection was saved at all (an empty one allows none). The hub's
	// environment can cap it (PAPAYA_CHAT_MACHINES); the default when neither
	// is set is the hub's (internal/httpapi chat_machines.go).
	ChatMachines       []string `json:"chatMachines,omitempty"`
	ChatMachinesChosen bool     `json:"chatMachinesChosen,omitempty"`
	// VoiceDevices are the devices that run agents (no person session) on
	// which a person turned Conductor calls on, from an enrolled device. A
	// call without a person session is allowed only on one of these, and
	// turning it off ends a live call there (Sol's review, 2026-12-06).
	VoiceDevices []VoiceDevice `json:"voiceDevices,omitempty"`
	// Links are the other Papaya hubs this hub's admin linked (links.go):
	// their agents and this hub's may message each other once both sides
	// have added the link.
	Links []Link `json:"links,omitempty"`
}

// VoiceDevice is one device on which Login allowed Conductor calls.
type VoiceDevice struct {
	Login  string `json:"login"`
	NodeID string `json:"nodeId"`
	At     int64  `json:"at"` // unix ms
}

// settingsVersion is written with every save. 2 added Devices; 3 added
// Bootstrap and MachineIDs. A file written by an earlier version reads the
// same, with nothing enrolled or verified; one with devices counts as having
// used its bootstrap.
const settingsVersion = 3

// Device roles. Only a person's device is ever enrolled: a worker is what
// every node is until then, so it needs no entry.
const DevicePerson = "person"

// Device is one enrolled tailnet node, by its stable node id.
type Device struct {
	NodeID     string `json:"nodeId"`
	Label      string `json:"label"`
	Role       string `json:"role"`
	EnrolledBy string `json:"enrolledBy"`
	EnrolledAt int64  `json:"enrolledAt"` // unix milliseconds
}

// Member is a teammate: a tailnet identity (a login name such as
// "ariosto@example.com", or a tag such as "tag:ariosto") and the machines they
// may open terminals on. A member sees only their own tabs, only on those
// machines, and can change no setting.
type Member struct {
	Login    string   `json:"login"`
	Machines []string `json:"machines"`
}

// Store is the settings file, safe for concurrent use.
type Store struct {
	mu   sync.Mutex
	path string
	s    Settings
}

// Open reads the settings at path. A missing file is a fresh install, not an
// error.
func Open(path string) (*Store, error) {
	st := &Store{path: path, s: Settings{Version: settingsVersion}}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return st, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(raw, &st.s); err != nil {
		return nil, err
	}
	return st, nil
}

// Get returns a copy of the current settings.
func (st *Store) Get() Settings {
	st.mu.Lock()
	defer st.mu.Unlock()
	return clone(st.s)
}

// Update applies fn and saves the result. The file is replaced atomically, so
// a crash mid-write leaves the previous version intact rather than half a file.
func (st *Store) Update(fn func(*Settings)) error {
	return st.update(func(s *Settings) error {
		fn(s)
		return nil
	})
}

// update is Update for a change that can be refused: when fn returns an
// error nothing is saved. The check and the change happen under one lock, so
// a decision fn makes from the settings still holds when they are saved.
func (st *Store) update(fn func(*Settings) error) error {
	st.mu.Lock()
	defer st.mu.Unlock()

	next := clone(st.s)
	if err := fn(&next); err != nil {
		return err
	}
	next.Version = settingsVersion

	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o700); err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, st.path); err != nil {
		os.Remove(tmp)
		return err
	}
	st.s = next
	return nil
}

// Machine returns the saved entry for host, matched by short name, full name,
// or first DNS label, so either spelling of a machine finds it.
func (st *Store) Machine(host string) (Machine, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return find(st.s.Machines, host)
}

// UserFor is the account chosen for host in the setup screen, or "".
func (st *Store) UserFor(host string) string {
	m, ok := st.Machine(host)
	if !ok {
		return ""
	}
	return m.User
}

// Hosts lists the chosen machines by name, in a stable order.
func (st *Store) Hosts() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]string, 0, len(st.s.Machines))
	for _, m := range st.s.Machines {
		out = append(out, m.Name)
	}
	sort.Strings(out)
	return out
}

func find(ms []Machine, host string) (Machine, bool) {
	h := norm(host)
	if h == "" {
		return Machine{}, false
	}
	label := firstLabel(h)
	for _, m := range ms {
		if norm(m.Name) == h || norm(m.FQDN) == h {
			return m, true
		}
	}
	for _, m := range ms {
		if firstLabel(norm(m.Name)) == label || firstLabel(norm(m.FQDN)) == label {
			return m, true
		}
	}
	return Machine{}, false
}

// DialName is the name a machine is dialled by for host. A machine shared
// into the tailnet from another one (a teammate's:
// ariosto.tailf67c81.ts.net) is configured by its full name, and its short
// name does not resolve here (MagicDNS answers short names only for the
// tailnet's own machines), yet pickers list it by the short name (Alex,
// 2026-12-13: Ariosto's machine could not be opened). A short name that is no
// configured machine's own name but the first label of exactly one
// configured machine's full name is that machine's full name; anything else
// is dialled as given.
func (st *Store) DialName(host string) string {
	h := norm(host)
	if h == "" || strings.Contains(h, ".") {
		return host
	}
	hit, n := "", 0
	for _, m := range st.Get().Machines {
		if norm(m.Name) == h {
			return host // configured by this very name
		}
		full := m.Name
		if m.FQDN != "" {
			full = m.FQDN
		}
		if f := norm(full); strings.Contains(f, ".") && firstLabel(f) == h {
			hit, n = full, n+1
		}
	}
	if n == 1 {
		return hit
	}
	return host
}

func norm(h string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), ".")) }

func firstLabel(h string) string {
	if net.ParseIP(h) != nil {
		return h
	}
	if i := strings.Index(h, "."); i > 0 {
		return h[:i]
	}
	return h
}

func clone(s Settings) Settings {
	out := s
	out.Machines = append([]Machine(nil), s.Machines...)
	out.Seen = append([]string(nil), s.Seen...)
	out.Team = make([]Member, 0, len(s.Team))
	for _, m := range s.Team {
		out.Team = append(out.Team, Member{Login: m.Login, Machines: append([]string(nil), m.Machines...)})
	}
	if len(out.Team) == 0 {
		out.Team = nil
	}
	out.Devices = append([]Device(nil), s.Devices...)
	if s.Bootstrap != nil {
		b := *s.Bootstrap
		out.Bootstrap = &b
	}
	out.MachineIDs = append([]MachineID(nil), s.MachineIDs...)
	out.ChatMachines = append([]string(nil), s.ChatMachines...)
	out.Links = append([]Link(nil), s.Links...)
	return out
}

// SetChatMachines saves the selection of machines chat may run on (names
// of configured machines, as the caller resolved them).
func (st *Store) SetChatMachines(names []string) error {
	return st.Update(func(s *Settings) {
		s.ChatMachines = append([]string(nil), names...)
		s.ChatMachinesChosen = true
	})
}

// AccountResolver combines the three places a host's remote account can come
// from, in order: an explicit per-host setting (PAPAYA_HOSTS "user@host"), the
// account chosen in the setup screen, then the one default (PAPAYA_SSH_USER).
// Environment settings win wherever they say something, so an existing
// configuration behaves exactly as before.
func AccountResolver(explicit, chosen func(string) string, fallback string) func(string) string {
	return func(host string) string {
		if explicit != nil {
			if u := explicit(host); u != "" {
				return u
			}
		}
		if chosen != nil {
			if u := chosen(host); u != "" {
				return u
			}
		}
		return fallback
	}
}

// ErrInvalidTeam is returned by SetTeam for a team that cannot be saved.
var ErrInvalidTeam = errors.New("invalid team")

// TeamSize is the number of team members, without copying the settings.
func (st *Store) TeamSize() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.s.Team)
}

// Team returns a copy of the team.
func (st *Store) Team() []Member {
	return st.Get().Team
}

// SetTeam replaces the team. Every machine named must be one already chosen in
// setup, and is stored under that machine's name; logins must be unique. The
// admin's own identities can never be members (isAdmin reports them), so a
// member entry can never shadow, or be confused with, full access.
func (st *Store) SetTeam(team []Member, isAdmin func(login string) bool) error {
	st.mu.Lock()
	machines := append([]Machine(nil), st.s.Machines...)
	st.mu.Unlock()

	seen := map[string]bool{}
	clean := make([]Member, 0, len(team))
	for _, m := range team {
		login := strings.TrimSpace(m.Login)
		if login == "" || strings.ContainsAny(login, " \t\r\n") || len(login) > 200 {
			return fmt.Errorf("%w: %q is not a tailnet login or tag", ErrInvalidTeam, m.Login)
		}
		key := strings.ToLower(login)
		if seen[key] {
			return fmt.Errorf("%w: %s is listed twice", ErrInvalidTeam, login)
		}
		if isAdmin != nil && isAdmin(login) {
			return fmt.Errorf("%w: %s already has full access", ErrInvalidTeam, login)
		}
		seen[key] = true

		var names []string
		have := map[string]bool{}
		for _, name := range m.Machines {
			mc, ok := find(machines, name)
			if !ok || norm(mc.Name) != norm(name) && norm(mc.FQDN) != norm(name) {
				return fmt.Errorf("%w: %s is not one of the machines set up in papaya", ErrInvalidTeam, name)
			}
			if !have[mc.Name] {
				have[mc.Name] = true
				names = append(names, mc.Name)
			}
		}
		sort.Strings(names)
		clean = append(clean, Member{Login: login, Machines: names})
	}
	sort.Slice(clean, func(i, j int) bool { return strings.ToLower(clean[i].Login) < strings.ToLower(clean[j].Login) })
	return st.Update(func(s *Settings) { s.Team = clean })
}

// MemberOf matches a caller to a team member: by login (without regard to
// case), or, for a tagged machine with no login, by one of its tags. It returns
// the member's identity as stored, which becomes the owner of their tabs.
func (st *Store) MemberOf(login string, tags []string) (string, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if login != "" {
		for _, m := range st.s.Team {
			if !strings.HasPrefix(m.Login, "tag:") && strings.EqualFold(m.Login, login) {
				return m.Login, true
			}
		}
	}
	for _, t := range tags {
		for _, m := range st.s.Team {
			if strings.HasPrefix(m.Login, "tag:") && m.Login == t {
				return m.Login, true
			}
		}
	}
	return "", false
}

// IsMember reports whether key (as returned by MemberOf) is on the team now.
func (st *Store) IsMember(key string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, m := range st.s.Team {
		if m.Login == key {
			return true
		}
	}
	return false
}

// MemberMachines is the machines a member may use, read fresh so a change in
// the team takes effect on the very next request.
func (st *Store) MemberMachines(key string) []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, m := range st.s.Team {
		if m.Login == key {
			return append([]string(nil), m.Machines...)
		}
	}
	return nil
}

// MachineFor resolves host to one of the allowed machine names, strictly: the
// name itself, the machine's full tailnet name, or (for a bare name with no
// dots) its first label. An address matches only if it is literally listed.
// The returned name is what papaya dials, so a member can never steer a
// connection to a host merely sharing a first label with their machine.
func (st *Store) MachineFor(allowed []string, host string) (string, bool) {
	h := norm(host)
	if h == "" {
		return "", false
	}
	st.mu.Lock()
	machines := append([]Machine(nil), st.s.Machines...)
	st.mu.Unlock()

	isIP := net.ParseIP(h) != nil
	for _, name := range allowed {
		n := norm(name)
		// Only a machine that is still set up in papaya counts: one the admin
		// removed is gone for its member too.
		mc, ok := find(machines, name)
		if !ok || norm(mc.Name) != n {
			continue
		}
		if h == n {
			return name, true
		}
		if isIP {
			continue
		}
		if mc.FQDN != "" && h == norm(mc.FQDN) {
			return name, true
		}
		if !strings.Contains(h, ".") && net.ParseIP(n) == nil && h == firstLabel(n) {
			return name, true
		}
	}
	return "", false
}

// PruneTeam drops from every member any machine that is no longer set up, so
// removing a machine in setup removes it from its teammate as well.
func PruneTeam(s *Settings) {
	for i := range s.Team {
		var keep []string
		for _, name := range s.Team[i].Machines {
			if mc, ok := find(s.Machines, name); ok && norm(mc.Name) == norm(name) {
				keep = append(keep, name)
			}
		}
		s.Team[i].Machines = keep
	}
}

// Errors from the device calls.
var (
	// ErrInvalidDevice: the node id or label cannot be stored.
	ErrInvalidDevice = errors.New("invalid device")
	// ErrNotFirstDevice: an enrolment allowed only as the first device came
	// when a device was already enrolled.
	ErrNotFirstDevice = errors.New("a device is already enrolled")
)

// MaxDevices bounds the enrolled devices, so the list a request is checked
// against stays small.
const MaxDevices = 64

// ValidNodeID reports whether id looks like a tailnet stable node id: 1 to
// 64 letters, digits, '-', '_' or '.'. It keeps anything else (a path, a
// newline for a log line) out of the settings file.
func ValidNodeID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// Devices returns a copy of the enrolled devices.
func (st *Store) Devices() []Device {
	return st.Get().Devices
}

// Device returns the enrolled device with this node id. The id is compared
// exactly: node ids are opaque and case matters.
func (st *Store) Device(nodeID string) (Device, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if nodeID == "" {
		return Device{}, false
	}
	for _, d := range st.s.Devices {
		if d.NodeID == nodeID {
			return d, true
		}
	}
	return Device{}, false
}

// EnrollDevice enrols d as a person's device, or relabels it when it is
// enrolled already. With firstOnly, it succeeds only while no device at all
// is enrolled (the bootstrap of the first device), decided under the same
// lock as the save, so two first enrolments cannot both succeed. Who may
// enrol is the caller's to check.
func (st *Store) EnrollDevice(d Device, firstOnly bool) error {
	if !ValidNodeID(d.NodeID) {
		return fmt.Errorf("%w: %q is not a tailnet node id", ErrInvalidDevice, d.NodeID)
	}
	d.Label = strings.TrimSpace(d.Label)
	if d.Label == "" || len(d.Label) > 64 || strings.ContainsFunc(d.Label, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("%w: a label is 1 to 64 printable characters", ErrInvalidDevice)
	}
	d.Role = DevicePerson
	return st.update(func(s *Settings) error {
		if firstOnly && len(s.Devices) > 0 {
			return ErrNotFirstDevice
		}
		for i := range s.Devices {
			if s.Devices[i].NodeID == d.NodeID {
				s.Devices[i].Label = d.Label
				return nil
			}
		}
		if len(s.Devices) >= MaxDevices {
			return fmt.Errorf("%w: at most %d devices", ErrInvalidDevice, MaxDevices)
		}
		s.Devices = append(s.Devices, d)
		markConsumed(s, d.EnrolledBy, d.EnrolledAt)
		return nil
	})
}

// RemoveDevice removes the device with this node id and reports whether it
// was enrolled.
func (st *Store) RemoveDevice(nodeID string) (bool, error) {
	removed := false
	err := st.update(func(s *Settings) error {
		keep := s.Devices[:0]
		for _, d := range s.Devices {
			if d.NodeID == nodeID {
				removed = true
				continue
			}
			keep = append(keep, d)
		}
		s.Devices = keep
		if len(s.Devices) == 0 {
			s.Devices = nil
		}
		if removed {
			// A device existed, so the bootstrap was used: removing the last
			// one must not reopen it.
			markConsumed(s, "", 0)
		}
		return nil
	})
	return removed && err == nil, err
}

// VoiceAllowed reports whether login turned Conductor calls on for nodeID.
func (st *Store) VoiceAllowed(login, nodeID string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if login == "" || nodeID == "" {
		return false
	}
	for _, v := range st.s.VoiceDevices {
		if v.Login == login && v.NodeID == nodeID {
			return true
		}
	}
	return false
}

// VoiceDevicesOf lists the devices on which login allowed Conductor calls.
func (st *Store) VoiceDevicesOf(login string) []VoiceDevice {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []VoiceDevice
	for _, v := range st.s.VoiceDevices {
		if v.Login == login {
			out = append(out, v)
		}
	}
	return out
}

// SetVoiceDevice turns Conductor calls on (on) or off for login on nodeID.
// Who may is the caller's to check.
func (st *Store) SetVoiceDevice(login, nodeID string, on bool, at int64) error {
	if login == "" || !ValidNodeID(nodeID) {
		return fmt.Errorf("not a device")
	}
	return st.update(func(s *Settings) error {
		keep := s.VoiceDevices[:0]
		for _, v := range s.VoiceDevices {
			if v.Login == login && v.NodeID == nodeID {
				continue
			}
			keep = append(keep, v)
		}
		if on {
			keep = append(keep, VoiceDevice{Login: login, NodeID: nodeID, At: at})
		}
		s.VoiceDevices = keep
		return nil
	})
}
