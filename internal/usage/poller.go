package usage

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Drivers the poller reads.
const (
	DriverClaude = "claude"
	DriverCodex  = "codex"
	DriverGemini = "gemini"
)

// DefaultEvery is how often accounts are read. T3 Code reads every 5
// minutes; Anthropic's usage endpoint rate-limits (429) readers that ask
// that often, and the agents' own streams fill the windows in after every
// turn, so Papaya asks every 15.
const DefaultEvery = 15 * time.Minute

// Backoff after a refusal to answer now (429) or a provider error (5xx, no
// connection), per account, when the provider does not say how long:
// 10 minutes, doubling, at most 2 hours. On-demand refreshes wait too.
const (
	backoffFirst = 10 * time.Minute
	backoffMax   = 2 * time.Hour
)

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
	// ClaudeURL, CodexURL and GeminiURL override the providers' endpoints
	// (tests).
	ClaudeURL, CodexURL, GeminiURL string
	// GeminiVersion, when set, is the Gemini CLI version the machines run
	// (from the probe), for the User-Agent Code Assist expects.
	GeminiVersion func() string
	Now           func() time.Time

	mu   sync.Mutex
	last map[string]time.Time // key -> last reading started
	busy map[string]bool
	// streamOnly: Claude sign-ins the provider refused to report on (401 or
	// 403), and since when; they are asked again after streamOnlyFor.
	streamOnly map[string]time.Time
	// logged: what was written to the hub log once per account.
	logged map[string]string
	// skipUntil: accounts restored from the file, read too recently to be
	// read again at start-up (Persist).
	skipUntil map[string]time.Time
	// Changed, when set, is called after a poll (its state changed).
	Changed func()
	// backoff: accounts not to ask before until, and the last wait.
	backoff map[string]backoffState
}

type backoffState struct {
	until time.Time
	step  time.Duration
}

// streamOnlyFor is how long a sign-in that refused is not asked again.
const streamOnlyFor = 6 * time.Hour

// Words of a stream-only reading.
const (
	claudeStreamOnly = "This sign-in can't report its usage; it fills in after each turn."
	codexNoNumbers   = "ChatGPT does not tell Papaya this account's usage; see it on ChatGPT."
	geminiNoQuota    = "Google does not report this sign-in's quota."
)

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Run reads every account now and then every Every until ctx ends.
func (p *Poller) every() time.Duration {
	if p.Every > 0 {
		return p.Every
	}
	return DefaultEvery
}

func (p *Poller) Run(ctx context.Context) {
	every := p.every()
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
	if p.Changed != nil {
		p.Changed()
	}
}

func (p *Poller) start(key string, forced bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last, p.busy = map[string]time.Time{}, map[string]bool{}
	}
	if p.busy[key] || (forced && p.now().Sub(p.last[key]) < minForced) || p.now().Before(p.backoff[key].until) ||
		(!forced && p.now().Before(p.skipUntil[key])) {
		return false
	}
	delete(p.skipUntil, key)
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
	if a.Driver != DriverClaude && a.Driver != DriverCodex && a.Driver != DriverGemini && a.Driver != DriverOpenRouter {
		p.Store.Set(a.Key, Limits{CheckedAt: now, Windows: []Window{}, Unavailable: &Unavailable{Reason: ReasonUnsupported}})
		return
	}
	if a.Driver == DriverCodex {
		// Papaya's ChatGPT sign-in is token sharing for the API (resource
		// api.openai.com/v1): ChatGPT's usage page refuses it (401), and
		// Codex runs on it as a custom provider with no ChatGPT account, so
		// it reports no limits either. As T3 Code does for such accounts:
		// no numbers, a link to ChatGPT's own page. A reading that does
		// come (a probe or a stream, should Codex start reporting) is kept.
		if l, ok := p.Store.Get(a.Key); !ok || len(l.Windows) == 0 {
			ext := ChatGPTUsage
			p.Store.Set(a.Key, Limits{CheckedAt: now, Windows: []Window{}, External: &ext,
				Unavailable: &Unavailable{Reason: ReasonUnsupported, Message: codexNoNumbers}})
		}
		return
	}
	if p.refusedRecently(a.Key) {
		return
	}
	token, _, err := a.Token()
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
	if a.Driver == DriverOpenRouter {
		l, err = FetchOpenRouter(rctx, p.HTTP, "", token, now)
	} else if a.Driver == DriverGemini {
		v := ""
		if p.GeminiVersion != nil {
			v = p.GeminiVersion()
		}
		l, err = FetchGemini(rctx, p.HTTP, p.GeminiURL, token, GeminiUserAgent(v), now)
	} else {
		l, err = FetchClaude(rctx, p.HTTP, p.ClaudeURL, token, now)
	}
	var he *HTTPError
	var np *NoProjectError
	if errors.As(err, &np) {
		p.logOnce(a.Key, "usage: "+a.Key+": Code Assist named no project; its answer: "+np.Shape)
		if np.UnsupportedClient {
			p.refuse(a.Key) // not asked again for 6 hours
		}
		// Not a failure: nothing to read until the account has a project.
		// Asked again at the next poll (one cheap call).
		p.Store.Set(a.Key, Limits{CheckedAt: now, Unavailable: &Unavailable{Reason: ReasonUnsupported, Message: np.Error()}})
		return
	}
	if a.Driver == DriverGemini && errors.As(err, &he) && (he.Status == http.StatusUnauthorized || he.Status == http.StatusForbidden) {
		// Not a Code Assist sign-in Google reports quota for.
		p.refuse(a.Key)
		p.Store.Set(a.Key, Limits{CheckedAt: now, Unavailable: &Unavailable{Reason: ReasonUnsupported, Message: geminiNoQuota}})
		return
	}
	if a.Driver == DriverClaude && errors.As(err, &he) && (he.Status == http.StatusUnauthorized || he.Status == http.StatusForbidden) {
		// Anthropic refuses this account's usage reading (seen with one of
		// two setup tokens made the same way, so not the token type); the
		// agent's rate_limit_event fills it in after each turn.
		p.refuse(a.Key)
		p.Store.Set(a.Key, Limits{CheckedAt: now, Unavailable: &Unavailable{Reason: ReasonStreamOnly, Message: claudeStreamOnly}})
		return
	}
	if err != nil {
		// A refusal to answer now (429) or a passing provider error: wait,
		// longer each time, and keep showing what is known (the last good
		// reading, the stream's windows) as it is; the page says when it
		// was checked. Only an account with nothing known says why.
		p.backOff(a.Key, err)
		if cur, ok := p.Store.Get(a.Key); !ok || len(cur.Windows) == 0 {
			msg := err.Error()
			if errors.As(err, &he) && he.Status == http.StatusTooManyRequests {
				msg = "The provider asked Papaya to wait before reading usage again; it fills in after each turn meanwhile."
			}
			p.Store.Set(a.Key, Limits{CheckedAt: now, Unavailable: &Unavailable{Reason: ReasonFailed, Message: msg}})
		}
		return
	}
	p.mu.Lock()
	delete(p.streamOnly, a.Key)
	delete(p.backoff, a.Key)
	p.mu.Unlock()
	p.Store.Set(a.Key, l)
}

// backOff sets key's wait after err: what the provider asked
// (Retry-After), else 10 minutes doubling up to 2 hours.
func (p *Poller) backOff(key string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.backoff == nil {
		p.backoff = map[string]backoffState{}
	}
	b := p.backoff[key]
	switch {
	case b.step == 0:
		b.step = backoffFirst
	default:
		b.step = min(b.step*2, backoffMax)
	}
	wait := b.step
	var he *HTTPError
	if errors.As(err, &he) && he.RetryAfter > 0 {
		wait = min(max(he.RetryAfter, minForced), 6*time.Hour)
	}
	b.until = p.now().Add(wait)
	p.backoff[key] = b
}

// logOnce writes line to the hub log, once per account and line.
func (p *Poller) logOnce(key, line string) {
	p.mu.Lock()
	if p.logged == nil {
		p.logged = map[string]string{}
	}
	if p.logged[key] == line {
		p.mu.Unlock()
		return
	}
	p.logged[key] = line
	p.mu.Unlock()
	log.Print(line)
}

// refuse marks key as refused: not asked again for streamOnlyFor.
func (p *Poller) refuse(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.streamOnly == nil {
		p.streamOnly = map[string]time.Time{}
	}
	p.streamOnly[key] = p.now()
}

func (p *Poller) refusedRecently(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.streamOnly[key]
	return ok && p.now().Sub(at) < streamOnlyFor
}
