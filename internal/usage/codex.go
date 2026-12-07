package usage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// CodexUsageURL is ChatGPT's usage endpoint for a ChatGPT sign-in (T3 Code's
// cliproxyApi.ts, CODEX_HUB).
const CodexUsageURL = "https://chatgpt.com/backend-api/wham/usage"

// CodexWindow is one window of a Codex rate-limit snapshot
// (account/rateLimits/read or account/rateLimits/updated).
type CodexWindow struct {
	UsedPercent        *float64 `json:"usedPercent"`
	ResetsAt           *int64   `json:"resetsAt"` // unix seconds
	WindowDurationMins *int64   `json:"windowDurationMins"`
}

// CodexSnapshot is Codex's rate-limit snapshot.
type CodexSnapshot struct {
	LimitID         string       `json:"limitId"`
	PlanType        string       `json:"planType"`
	Primary         *CodexWindow `json:"primary"`
	Secondary       *CodexWindow `json:"secondary"`
	IndividualLimit *struct {
		RemainingPercent float64 `json:"remainingPercent"`
		ResetsAt         int64   `json:"resetsAt"`
	} `json:"individualLimit"`
}

func codexKind(mins int64) string {
	switch {
	case mins >= monthMins:
		return KindMonthly
	case mins >= weekMins:
		return KindWeekly
	}
	return KindSession
}

func kindLabel(kind string) string {
	switch kind {
	case KindSession:
		return "Session"
	case KindWeekly:
		return "Weekly"
	}
	return "Monthly"
}

// CodexWindows turns a snapshot into windows. primary and secondary are
// positions, not fixed windows: the kind comes from the window's length;
// without one, primary is the 5-hour session (monthly on the Free and Go
// plans) and secondary the week. A snapshot of another limit (a model's own)
// is left out, as T3 does.
func CodexWindows(s CodexSnapshot) []Window {
	if s.LimitID != "" && s.LimitID != "codex" {
		return nil
	}
	monthlyPlan := s.PlanType == "free" || s.PlanType == "go"
	pos := []struct {
		id       string
		w        *CodexWindow
		fallback int64
	}{
		{"primary", s.Primary, map[bool]int64{true: monthMins, false: sessionMins}[monthlyPlan]},
		{"secondary", s.Secondary, weekMins},
	}
	var out []Window
	for _, p := range pos {
		if p.w == nil || p.w.UsedPercent == nil {
			continue
		}
		mins := p.fallback
		if p.w.WindowDurationMins != nil && *p.w.WindowDurationMins > 0 {
			mins = *p.w.WindowDurationMins
		}
		kind := codexKind(mins)
		w := Window{ID: p.id, Kind: kind, Label: kindLabel(kind), UsedPercent: ClampPercent(*p.w.UsedPercent), WindowMins: mins}
		if p.w.ResetsAt != nil && *p.w.ResetsAt > 0 {
			w.ResetsAt = *p.w.ResetsAt * 1000
		}
		out = append(out, w)
	}
	if il := s.IndividualLimit; il != nil {
		w := Window{ID: "individual", Kind: KindMonthly, Label: "Monthly credit limit", UsedPercent: ClampPercent(100 - il.RemainingPercent)}
		if il.ResetsAt > 0 {
			w.ResetsAt = il.ResetsAt * 1000
		}
		out = append(out, w)
	}
	sortWindows(out)
	return out
}

// CodexPlan is a plan type as people know it.
func CodexPlan(plan string) string {
	switch strings.ToLower(plan) {
	case "":
		return ""
	case "plus":
		return "ChatGPT Plus"
	case "pro":
		return "ChatGPT Pro"
	case "team":
		return "ChatGPT Team"
	case "go":
		return "ChatGPT Go"
	case "free":
		return "ChatGPT Free"
	}
	return "ChatGPT " + plan
}

// ParseCodexUsage reads /backend-api/wham/usage.
func ParseCodexUsage(raw []byte, now int64) (Limits, error) {
	var u struct {
		PlanType  string `json:"plan_type"`
		RateLimit *struct {
			Primary   *whamWindow `json:"primary_window"`
			Secondary *whamWindow `json:"secondary_window"`
		} `json:"rate_limit"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return Limits{}, errors.New("usage: ChatGPT's usage answer was not understood")
	}
	s := CodexSnapshot{PlanType: u.PlanType}
	if u.RateLimit != nil {
		s.Primary, s.Secondary = u.RateLimit.Primary.snapshot(), u.RateLimit.Secondary.snapshot()
	}
	ws := CodexWindows(s)
	if ws == nil {
		ws = []Window{}
	}
	return Limits{CheckedAt: now, Windows: ws, Plan: CodexPlan(u.PlanType)}, nil
}

type whamWindow struct {
	UsedPercent        *float64 `json:"used_percent"`
	ResetAt            *int64   `json:"reset_at"`
	LimitWindowSeconds *int64   `json:"limit_window_seconds"`
}

func (w *whamWindow) snapshot() *CodexWindow {
	if w == nil {
		return nil
	}
	cw := &CodexWindow{UsedPercent: w.UsedPercent, ResetsAt: w.ResetAt}
	if w.LimitWindowSeconds != nil {
		m := *w.LimitWindowSeconds / 60
		cw.WindowDurationMins = &m
	}
	return cw
}

// FetchCodex reads a ChatGPT sign-in's usage with its access token and
// account id. url "" is CodexUsageURL.
func FetchCodex(ctx context.Context, hc *http.Client, url, token, accountID string, now int64) (Limits, error) {
	if url == "" {
		url = CodexUsageURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Limits{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("OpenAI-Beta", "codex-1")
	req.Header.Set("Originator", "Codex Desktop")
	if accountID != "" {
		req.Header.Set("Chatgpt-Account-Id", accountID)
	}
	raw, err := do(hc, req)
	if err != nil {
		return Limits{}, err
	}
	return ParseCodexUsage(raw, now)
}
