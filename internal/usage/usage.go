// Package usage is what Papaya knows of the usage limits of the accounts its
// agents run on: per account, a set of windows (the 5-hour session, the week,
// per-model weekly allowances, monthly credit), each with the share used and
// when it resets.
//
// The shape and the readings follow T3 Code (pingdotgg/t3code,
// packages/contracts/src/providerUsageLimits.ts and its Claude and Codex
// readers), which has them tried and tested:
//
//   - a reading polled from the provider for each hub account (Claude's
//     /api/oauth/usage, ChatGPT's /backend-api/wham/usage), every few minutes
//     and on demand (poller.go);
//   - sparse updates from the agents' own streams while they work (Claude's
//     rate_limit_event, Codex's account/rateLimits/updated), merged by window
//     id;
//   - the machine probe's Codex reading for a machine's own sign-in.
//
// A share is always the share USED, 0-100; the page shows what is left.
package usage

import (
	"math"
	"sort"
	"sync"
)

// Window kinds.
const (
	KindSession = "session"
	KindWeekly  = "weekly"
	KindMonthly = "monthly"
	KindOther   = "other"
)

// Reasons a reading is unavailable.
const (
	ReasonUnsupported = "unsupported" // the provider has no reading Papaya can make
	ReasonFailed      = "failed"      // the last reading failed (Message says why)
	ReasonSignIn      = "sign_in"     // the account needs a new sign-in
	// ReasonStreamOnly: this sign-in cannot be asked for its usage (a Claude
	// setup token's scope is inference only; Papaya's ChatGPT sign-in is
	// for the API, not ChatGPT's own site). Its windows come from what the
	// agent reports while it works, and for Codex from the machine probe.
	ReasonStreamOnly = "stream_only"
)

// Window is one usage window.
type Window struct {
	// ID is stable per window (five_hour, seven_day, seven_day_opus,
	// primary, secondary, ...): sparse updates are merged by it.
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	Label       string  `json:"label"`
	UsedPercent float64 `json:"usedPercent"`
	// ResetsAt is when the window resets, unix ms; 0 when unknown.
	ResetsAt   int64 `json:"resetsAt,omitempty"`
	WindowMins int64 `json:"windowMins,omitempty"`
}

// Unavailable says why there are no (current) numbers.
type Unavailable struct {
	Reason  string `json:"reason"`
	Message string `json:"message,omitempty"`
}

// Limits are one account's windows.
type Limits struct {
	// CheckedAt is when the windows were last read, unix ms.
	CheckedAt int64    `json:"checkedAt"`
	Windows   []Window `json:"windows"`
	Plan      string   `json:"plan,omitempty"`
	// Unavailable is set when the last reading failed or cannot be made.
	// Windows then still hold the last good reading, if any.
	Unavailable *Unavailable `json:"unavailable,omitempty"`
	// External is where the provider shows this account's usage itself,
	// when Papaya cannot read it (T3 Code's externalUsage).
	External *External `json:"external,omitempty"`
}

// External is a link to the provider's own usage page.
type External struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// ChatGPTUsage is ChatGPT's own usage page (T3 Code's link for ChatGPT
// subscription-sharing accounts, which report no numbers either).
var ChatGPTUsage = External{Label: "ChatGPT usage", URL: "https://chatgpt.com/#settings/Usage"}

// ClampPercent keeps a share within 0..100 (NaN becomes 0).
func ClampPercent(p float64) float64 {
	if math.IsNaN(p) || p < 0 {
		return 0
	}
	if p > 100 {
		return 100
	}
	return p
}

func (l Limits) clone() Limits {
	l.Windows = append([]Window(nil), l.Windows...)
	if l.Unavailable != nil {
		u := *l.Unavailable
		l.Unavailable = &u
	}
	if l.External != nil {
		e := *l.External
		l.External = &e
	}
	return l
}

// merge applies a sparse update: windows with a known id are replaced, new
// ones added; the order is kept stable (session, weekly, monthly, other,
// then by id).
func merge(old []Window, upd []Window) []Window {
	byID := map[string]int{}
	out := append([]Window(nil), old...)
	for i, w := range out {
		byID[w.ID] = i
	}
	for _, w := range upd {
		if i, ok := byID[w.ID]; ok {
			out[i] = w
		} else {
			byID[w.ID] = len(out)
			out = append(out, w)
		}
	}
	sortWindows(out)
	return out
}

var kindOrder = map[string]int{KindSession: 0, KindWeekly: 1, KindMonthly: 2, KindOther: 3}

func sortWindows(ws []Window) {
	sort.SliceStable(ws, func(i, j int) bool {
		ki, kj := kindOrder[ws[i].Kind], kindOrder[ws[j].Kind]
		if ki != kj {
			return ki < kj
		}
		// The account-wide window before per-model ones.
		if (ws[i].ID == "seven_day") != (ws[j].ID == "seven_day") {
			return ws[i].ID == "seven_day"
		}
		return ws[i].ID < ws[j].ID
	})
}

// Store holds the latest limits per account key ("hub:<id>" for a hub
// account, "machine:<machine>:<driver>" for a machine's own sign-in).
type Store struct {
	mu       sync.Mutex
	m        map[string]Limits
	onChange func()
}

// NewStore makes a store; onChange (may be nil) is called, without the
// store's lock, after every change.
func NewStore(onChange func()) *Store {
	return &Store{m: map[string]Limits{}, onChange: onChange}
}

func (s *Store) changed() {
	if s.onChange != nil {
		s.onChange()
	}
}

// Set records a full reading. A reading without windows that says why
// (Unavailable set) keeps the last good windows, as T3 does
// (resolveUsageLimitsAfterProbe): a failure, or a sign-in that only the
// agent's own reports fill in, does not blank the view.
func (s *Store) Set(key string, l Limits) {
	l = l.clone()
	for i := range l.Windows {
		l.Windows[i].UsedPercent = ClampPercent(l.Windows[i].UsedPercent)
	}
	sortWindows(l.Windows)
	s.mu.Lock()
	if old, ok := s.m[key]; ok && len(l.Windows) == 0 && l.Unavailable != nil {
		l.Windows, l.CheckedAt = old.Windows, old.CheckedAt
		if l.Plan == "" {
			l.Plan = old.Plan
		}
	}
	s.m[key] = l
	s.mu.Unlock()
	s.changed()
}

// Update merges windows a running agent reported (by id) into key's limits.
func (s *Store) Update(key string, ws []Window, now int64) {
	if len(ws) == 0 {
		return
	}
	for i := range ws {
		ws[i].UsedPercent = ClampPercent(ws[i].UsedPercent)
	}
	s.mu.Lock()
	l := s.m[key]
	l.Windows = merge(l.Windows, ws)
	l.CheckedAt = now
	l.Unavailable = nil
	s.m[key] = l
	s.mu.Unlock()
	s.changed()
}

// Delete forgets key (an account removed).
func (s *Store) Delete(key string) {
	s.mu.Lock()
	_, had := s.m[key]
	delete(s.m, key)
	s.mu.Unlock()
	if had {
		s.changed()
	}
}

// Get is key's limits.
func (s *Store) Get(key string) (Limits, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.m[key]
	return l.clone(), ok
}

// All is a copy of everything, for the page.
func (s *Store) All() map[string]Limits {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Limits, len(s.m))
	for k, l := range s.m {
		out[k] = l.clone()
	}
	return out
}

// HubKey is the store key of a hub account.
func HubKey(accountID string) string { return "hub:" + accountID }

// MachineKey is the store key of a machine's own sign-in of a driver.
func MachineKey(machine, driver string) string { return "machine:" + machine + ":" + driver }
