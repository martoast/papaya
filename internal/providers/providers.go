// Package providers holds what the hub knows about the agent CLIs on each
// machine and what the page is told about them (docs/chat/19-providers.md,
// 19.5 and 19.6). It does no I/O: the answers come from runner.ProbeOn and
// are put here by the caller.
package providers

import (
	"sort"
	"strings"
	"sync"

	"github.com/martoast/papaya/internal/runner"
)

// StateUnreachable is the one state a probe never reports: the hub says it
// when a machine has never answered for a driver. The other states are the
// probe's (runner.ProbeReady and the rest).
const StateUnreachable = "unreachable"

// Provider is what the page is told about one driver on one machine.
type Provider struct {
	Machine string `json:"machine"`
	Driver  string `json:"driver"`
	// Account names the sign-in used. Until there is a store of sign-ins
	// (19.7) it is the driver's name.
	Account string  `json:"account"`
	Label   string  `json:"label"`
	State   string  `json:"state"`
	Version string  `json:"version,omitempty"`
	Message string  `json:"message,omitempty"`
	Who     *Who    `json:"who,omitempty"`
	Models  []Model `json:"models"`
	Limits  *Limits `json:"limits,omitempty"`
	// CheckedAt is when the machine last answered (unix ms); for a machine
	// that never did, when it was last tried.
	CheckedAt int64 `json:"checkedAt"`
	// Stale says the last try failed and the rest is the answer before it.
	Stale bool `json:"stale,omitempty"`
}

// Who is the signed-in account. Email is masked (MaskEmail).
type Who struct {
	Kind  string `json:"kind"`
	Email string `json:"email,omitempty"`
	Plan  string `json:"plan,omitempty"`
}

// Model is one model a provider offers.
type Model struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	IsDefault     bool     `json:"isDefault"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"defaultEffort,omitempty"`
}

// Limits are the account's usage windows.
type Limits struct {
	Primary   *Window `json:"primary,omitempty"`
	Secondary *Window `json:"secondary,omitempty"`
}

// Window is one usage window; ResetsAt is in unix seconds.
type Window struct {
	UsedPercent float64 `json:"usedPercent"`
	WindowMins  int64   `json:"windowMins,omitempty"`
	ResetsAt    int64   `json:"resetsAt,omitempty"`
}

// Label is the name a driver is shown by.
func Label(driver string) string {
	switch driver {
	case runner.DriverClaude:
		return "Claude"
	case runner.DriverCodex:
		return "Codex"
	case runner.DriverGemini:
		return "Gemini"
	case runner.DriverAntigravity:
		return "Antigravity"
	}
	return driver
}

// MaskEmail shortens an address to its first letter and its domain:
// "alexander@example.com" becomes "a…@example.com". Anything that is not one
// name, one "@" and a domain gives "".
func MaskEmail(email string) string {
	email = strings.TrimSpace(email)
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" || domain == "" || strings.Contains(domain, "@") {
		return ""
	}
	for _, c := range email {
		if c <= 0x20 || c == 0x7f {
			return ""
		}
	}
	first := []rune(local)[0]
	return string(first) + "…@" + domain
}

// FromProbe turns a machine's answer into what the page is told: the email
// masked, hidden models left out, and where the executable is not copied.
// now is the time of the answer in unix ms.
func FromProbe(machine string, r runner.ProbeResult, now int64) Provider {
	p := Provider{
		Machine:   machine,
		Driver:    r.Driver,
		Account:   r.Driver,
		Label:     Label(r.Driver),
		State:     r.State,
		Version:   r.Version,
		Message:   r.Message,
		Models:    []Model{},
		CheckedAt: now,
	}
	if r.Who != nil {
		p.Who = &Who{Kind: r.Who.Kind, Email: MaskEmail(r.Who.Email), Plan: r.Who.Plan}
	}
	for _, m := range r.Models {
		if m.Hidden {
			continue
		}
		label := m.Label
		if label == "" {
			label = m.ID
		}
		p.Models = append(p.Models, Model{
			ID:            m.ID,
			Label:         label,
			IsDefault:     m.IsDefault,
			Efforts:       append([]string(nil), m.Efforts...),
			DefaultEffort: m.DefaultEffort,
		})
	}
	if r.Driver == runner.DriverClaude && r.State == runner.ProbeReady && len(p.Models) == 0 {
		p.Models = ClaudeModels(r.Version)
	}
	if r.Limits != nil {
		conv := func(w *runner.ProbeWindow) *Window {
			if w == nil {
				return nil
			}
			return &Window{UsedPercent: w.UsedPercent, WindowMins: w.WindowMins, ResetsAt: w.ResetsAt}
		}
		if l := (Limits{Primary: conv(r.Limits.Primary), Secondary: conv(r.Limits.Secondary)}); l.Primary != nil || l.Secondary != nil {
			p.Limits = &l
		}
	}
	return p
}

// clone copies a provider with everything it points to, so what the cache
// holds and what a caller holds never share memory.
func (p Provider) clone() Provider {
	if p.Who != nil {
		w := *p.Who
		p.Who = &w
	}
	models := make([]Model, len(p.Models))
	for i, m := range p.Models {
		m.Efforts = append([]string(nil), m.Efforts...)
		models[i] = m
	}
	p.Models = models
	if p.Limits != nil {
		l := *p.Limits
		if l.Primary != nil {
			w := *l.Primary
			l.Primary = &w
		}
		if l.Secondary != nil {
			w := *l.Secondary
			l.Secondary = &w
		}
		p.Limits = &l
	}
	return p
}

type key struct{ machine, driver string }

type entry struct {
	p Provider
	// answered says the machine has answered at least once (Put); an entry
	// made by Fail alone has not.
	answered bool
	// triedAt is the time of the last Put or Fail (unix ms).
	triedAt int64
}

// Cache is the hub's memory of the last answer per machine and driver. It is
// safe for use from several goroutines; what it returns is the caller's own
// copy. The zero value is ready.
type Cache struct {
	mu sync.Mutex
	m  map[key]entry
}

// NewCache returns an empty cache.
func NewCache() *Cache { return &Cache{} }

// Put records an answer from the machine (FromProbe), replacing what was
// known: the entry is not stale and its CheckedAt is the answer's.
func (c *Cache) Put(p Provider) {
	p = p.clone()
	p.Stale = false
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[key]entry{}
	}
	c.m[key{p.Machine, p.Driver}] = entry{p: p, answered: true, triedAt: p.CheckedAt}
}

// Fail records that the machine could not be asked at time now (unix ms).
// When it answered before, that answer stays, with its state, who, models
// and CheckedAt, and is marked stale (19.5: "one failed probe keeps the last
// good answer and marks it stale"). When it never answered, the entry says
// "unreachable" with message, as of now.
func (c *Cache) Fail(machine, driver string, now int64, message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[key]entry{}
	}
	k := key{machine, driver}
	e := c.m[k]
	if e.answered {
		e.p.Stale = true
	} else {
		e.p = Provider{
			Machine:   machine,
			Driver:    driver,
			Account:   driver,
			Label:     Label(driver),
			State:     StateUnreachable,
			Message:   message,
			Models:    []Model{},
			CheckedAt: now,
			Stale:     true,
		}
	}
	e.triedAt = now
	c.m[k] = e
}

// Get returns what is known about one driver on one machine.
func (c *Cache) Get(machine, driver string) (Provider, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key{machine, driver}]
	if !ok {
		return Provider{}, false
	}
	return e.p.clone(), true
}

// List returns what is known about one machine, ordered by driver.
func (c *Cache) List(machine string) []Provider {
	return c.collect(func(k key) bool { return k.machine == machine })
}

// All returns everything known, ordered by machine and then driver.
func (c *Cache) All() []Provider {
	return c.collect(func(key) bool { return true })
}

func (c *Cache) collect(want func(key) bool) []Provider {
	c.mu.Lock()
	out := []Provider{}
	for k, e := range c.m {
		if want(k) {
			out = append(out, e.p.clone())
		}
	}
	c.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Machine != out[j].Machine {
			return out[i].Machine < out[j].Machine
		}
		return out[i].Driver < out[j].Driver
	})
	return out
}

// Fresh tells whether the machine need not be asked again yet: it was asked
// (with or without an answer) less than maxAgeMs before now. A failed try
// counts, so a machine that is down is retried once per maxAgeMs and not on
// every look. A try dated after now does not count.
func (c *Cache) Fresh(machine, driver string, now, maxAgeMs int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key{machine, driver}]
	if !ok {
		return false
	}
	age := now - e.triedAt
	return age >= 0 && age < maxAgeMs
}
