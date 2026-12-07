package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	sessionMins = 5 * 60
	weekMins    = 7 * 24 * 60
	monthMins   = 30 * 24 * 60
)

// ClaudeUsageURL is Anthropic's usage endpoint for an OAuth sign-in (what
// Claude Code's /usage reads; T3 Code's cliproxyApi.ts).
const ClaudeUsageURL = "https://api.anthropic.com/api/oauth/usage"

// claudeUserAgent: the endpoint can answer 429 without a Claude Code user
// agent (T3 Code).
const claudeUserAgent = "claude-code/2.1.273"

type claudeWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *string  `json:"resets_at"`
}

type claudeUsage struct {
	FiveHour   *claudeWindow `json:"five_hour"`
	SevenDay   *claudeWindow `json:"seven_day"`
	ExtraUsage *struct {
		IsEnabled    bool     `json:"is_enabled"`
		MonthlyLimit *float64 `json:"monthly_limit"`
		UsedCredits  *float64 `json:"used_credits"`
		Utilization  *float64 `json:"utilization"`
	} `json:"extra_usage"`
	Limits []struct {
		Kind     string   `json:"kind"`
		Percent  *float64 `json:"percent"`
		ResetsAt *string  `json:"resets_at"`
		Scope    *struct {
			Model *struct {
				DisplayName string `json:"display_name"`
			} `json:"model"`
		} `json:"scope"`
	} `json:"limits"`
}

func isoMs(s *string) int64 {
	if s == nil || *s == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, *s)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

// scopeToken is a model's display name as a window id part ("Opus 4.5" ->
// "opus_4_5").
func scopeToken(name string) string {
	var b strings.Builder
	under := false
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			under = false
		} else if !under && b.Len() > 0 {
			b.WriteByte('_')
			under = true
		}
	}
	return strings.TrimSuffix(b.String(), "_")
}

// ParseClaudeUsage reads /api/oauth/usage: five_hour and seven_day
// (utilization 0-100), per-model weekly allowances (limits[kind
// weekly_scoped]) and extra usage (a monthly spend window).
func ParseClaudeUsage(raw []byte, now int64) (Limits, error) {
	var u claudeUsage
	if err := json.Unmarshal(raw, &u); err != nil {
		return Limits{}, errors.New("usage: Claude's usage answer was not understood")
	}
	l := Limits{CheckedAt: now, Windows: []Window{}}
	add := func(id, kind, label string, mins int64, w *claudeWindow) {
		if w == nil || w.Utilization == nil {
			return
		}
		l.Windows = append(l.Windows, Window{ID: id, Kind: kind, Label: label, UsedPercent: ClampPercent(*w.Utilization),
			ResetsAt: isoMs(w.ResetsAt), WindowMins: mins})
	}
	add("five_hour", KindSession, "Session", sessionMins, u.FiveHour)
	add("seven_day", KindWeekly, "Weekly", weekMins, u.SevenDay)
	for _, lim := range u.Limits {
		if lim.Kind != "weekly_scoped" || lim.Percent == nil || lim.Scope == nil || lim.Scope.Model == nil || lim.Scope.Model.DisplayName == "" {
			continue
		}
		name := lim.Scope.Model.DisplayName
		l.Windows = append(l.Windows, Window{ID: "seven_day_" + scopeToken(name), Kind: KindWeekly, Label: "Weekly · " + name,
			UsedPercent: ClampPercent(*lim.Percent), ResetsAt: isoMs(lim.ResetsAt), WindowMins: weekMins})
	}
	if x := u.ExtraUsage; x != nil && x.IsEnabled {
		var pct *float64
		if x.UsedCredits != nil && x.MonthlyLimit != nil && *x.MonthlyLimit > 0 && *x.UsedCredits >= 0 {
			p := *x.UsedCredits / *x.MonthlyLimit * 100
			pct = &p
		} else if x.Utilization != nil {
			pct = x.Utilization
		}
		if pct != nil {
			l.Windows = append(l.Windows, Window{ID: "monthly_spend", Kind: KindMonthly, Label: "Extra usage", UsedPercent: ClampPercent(*pct), WindowMins: monthMins})
		}
	}
	sortWindows(l.Windows)
	return l, nil
}

// claudeEventWindows are the event types with a window of their own.
var claudeEventWindows = map[string]Window{
	"five_hour": {ID: "five_hour", Kind: KindSession, Label: "Session", WindowMins: sessionMins},
	"seven_day": {ID: "seven_day", Kind: KindWeekly, Label: "Weekly", WindowMins: weekMins},
}

// ClaudeEventWindows reads a rate_limit_event's rate_limit_info: its own
// window (rateLimitType, utilization 0-1, resetsAt unix seconds) and the
// windows of unifiedWindows, when Claude Code sends them. Unknown types are
// dropped, as T3 drops unnamed buckets: they could not be reconciled with a
// reading.
func ClaudeEventWindows(raw json.RawMessage) []Window {
	var info struct {
		RateLimitType  string   `json:"rateLimitType"`
		Utilization    *float64 `json:"utilization"`
		ResetsAt       int64    `json:"resetsAt"`
		UnifiedWindows map[string]struct {
			Utilization *float64 `json:"utilization"`
			ResetsAt    int64    `json:"resetsAt"`
		} `json:"unifiedWindows"`
	}
	if json.Unmarshal(raw, &info) != nil {
		return nil
	}
	got := map[string]Window{}
	put := func(typ string, util *float64, resets int64) {
		base, ok := claudeEventWindows[typ]
		if !ok || util == nil {
			return
		}
		base.UsedPercent = ClampPercent(*util * 100)
		if resets > 0 {
			base.ResetsAt = resets * 1000
		}
		got[typ] = base
	}
	for typ, w := range info.UnifiedWindows {
		put(typ, w.Utilization, w.ResetsAt)
	}
	put(info.RateLimitType, info.Utilization, info.ResetsAt)
	out := make([]Window, 0, len(got))
	for _, w := range got {
		out = append(out, w)
	}
	sortWindows(out)
	return out
}

// FetchClaude reads a Claude sign-in's usage with its OAuth token (a setup
// token or an access token). url "" is ClaudeUsageURL. The error never
// quotes the token or the answer's body.
func FetchClaude(ctx context.Context, hc *http.Client, url, token string, now int64) (Limits, error) {
	if url == "" {
		url = ClaudeUsageURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Limits{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("User-Agent", claudeUserAgent)
	req.Header.Set("Accept", "application/json")
	raw, err := do(hc, req)
	if err != nil {
		return Limits{}, err
	}
	return ParseClaudeUsage(raw, now)
}

// HTTPError is a provider's refusal, by status only.
type HTTPError struct {
	Status int
	// RetryAfter is what the provider asked to wait (Retry-After), 0 when
	// it did not say.
	RetryAfter time.Duration
}

// retryAfter reads a Retry-After header: seconds, or an HTTP date.
func retryAfter(h string, now time.Time) time.Duration {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0
	}
	if n, err := strconv.Atoi(h); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

func (e *HTTPError) Error() string {
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Sprintf("the provider did not let this sign-in read its usage (%d)", e.Status)
	case http.StatusTooManyRequests:
		return "the provider asked to wait before reading usage again (429)"
	}
	return fmt.Sprintf("the provider's usage answer was %d", e.Status)
}

func do(hc *http.Client, req *http.Request) ([]byte, error) {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, errors.New("usage: the provider could not be reached")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, errors.New("usage: the provider's answer could not be read")
	}
	if resp.StatusCode/100 != 2 {
		return nil, &HTTPError{Status: resp.StatusCode, RetryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now())}
	}
	return raw, nil
}
