package usage

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Drivers the poller reads.
const (
	DriverClaude = "claude"
	DriverCodex  = "codex"
)

// DefaultEvery is how often accounts are read (T3 Code's default provider
// refresh, 5 minutes).
const DefaultEvery = 5 * time.Minute

// minForced is the least time between two on-demand readings of one account.
const minForced = 30 * time.Second

// Account is one hub account to read.
type Account struct {
	Key    string // HubKey(id)
	Driver string
	// Token is the account's current token and provider account id. It
	// returns ErrNoToken (wrapped or not) when there is none to use now.
	Token func() (token, accountID string, err error)
}

// ErrNoToken: no token can be used now (a stale subscription token, an
// account needing a sign-in). The reading is unavailable, not failed.
var ErrNoToken = errors.New("usage: no usable token now")

// Poller reads the hub's accounts' usage into a Store.
type Poller struct {
	Store    *Store
	Accounts func() []Account
	Every    time.Duration
	HTTP     *http.Client
	// ClaudeURL and CodexURL override the providers' endpoints (tests).
	ClaudeURL, CodexURL string
	Now                 func() time.Time

	mu   sync.Mutex
	last map[string]time.Time // key -> last reading started
	busy map[string]bool
}

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Run reads every account now and then every Every until ctx ends.
func (p *Poller) Run(ctx context.Context) {
	every := p.Every
	if every <= 0 {
		every = DefaultEvery
	}
	p.Poll(ctx, false)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.Poll(ctx, false)
		}
	}
}

// Poll reads every account (forced: an on-demand refresh, still at most
// once per 30 s per account) and forgets hub accounts that are gone.
func (p *Poller) Poll(ctx context.Context, forced bool) {
	accts := p.Accounts()
	live := map[string]bool{}
	var wg sync.WaitGroup
	for _, a := range accts {
		live[a.Key] = true
		if !p.start(a.Key, forced) {
			continue
		}
		wg.Add(1)
		go func(a Account) {
			defer wg.Done()
			defer p.done(a.Key)
			p.read(ctx, a)
		}(a)
	}
	wg.Wait()
	for key := range p.Store.All() {
		if strings.HasPrefix(key, "hub:") && !live[key] {
			p.Store.Delete(key)
		}
	}
}

func (p *Poller) start(key string, forced bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last, p.busy = map[string]time.Time{}, map[string]bool{}
	}
	if p.busy[key] || (forced && p.now().Sub(p.last[key]) < minForced) {
		return false
	}
	p.busy[key], p.last[key] = true, p.now()
	return true
}

func (p *Poller) done(key string) {
	p.mu.Lock()
	delete(p.busy, key)
	p.mu.Unlock()
}

func (p *Poller) read(ctx context.Context, a Account) {
	now := p.now().UnixMilli()
	if a.Driver != DriverClaude && a.Driver != DriverCodex {
		p.Store.Set(a.Key, Limits{CheckedAt: now, Windows: []Window{}, Unavailable: &Unavailable{Reason: ReasonUnsupported}})
		return
	}
	token, acct, err := a.Token()
	if err != nil {
		// Keep what the streams reported; just say why there is no reading.
		reason := ReasonFailed
		msg := "usage is read again once an agent has used this account"
		if !errors.Is(err, ErrNoToken) {
			reason, msg = ReasonSignIn, "this account needs a new sign-in"
		}
		p.Store.Set(a.Key, Limits{CheckedAt: now, Unavailable: &Unavailable{Reason: reason, Message: msg}})
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var l Limits
	if a.Driver == DriverClaude {
		l, err = FetchClaude(rctx, p.HTTP, p.ClaudeURL, token, now)
	} else {
		l, err = FetchCodex(rctx, p.HTTP, p.CodexURL, token, acct, now)
	}
	if err != nil {
		p.Store.Set(a.Key, Limits{CheckedAt: now, Unavailable: &Unavailable{Reason: ReasonFailed, Message: err.Error()}})
		return
	}
	p.Store.Set(a.Key, l)
}
