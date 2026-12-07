package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
)

// GeminiBaseURL is Google's Code Assist service, where a Gemini CLI sign-in
// runs and where the Gemini CLI reads its quota (google-gemini/gemini-cli,
// packages/core/src/code_assist/server.ts: loadCodeAssist,
// retrieveUserQuota; endpoint https://cloudcode-pa.googleapis.com,
// version v1internal).
const GeminiBaseURL = "https://cloudcode-pa.googleapis.com/v1internal"

// geminiBucket is one quota bucket (code_assist/types.ts BucketInfo).
type geminiBucket struct {
	RemainingFraction *float64 `json:"remainingFraction"`
	ResetTime         string   `json:"resetTime"`
	TokenType         string   `json:"tokenType"`
	ModelID           string   `json:"modelId"`
}

// ParseGeminiQuota reads retrieveUserQuota's answer: one window per model
// (and token type, when it is not requests), its share used being
// 1 - remainingFraction. Gemini's quotas are per model and reset daily, so
// they are of kind other, labelled by the model.
func ParseGeminiQuota(raw []byte, plan string, now int64) (Limits, error) {
	var q struct {
		Buckets []geminiBucket `json:"buckets"`
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return Limits{}, errors.New("usage: Gemini's quota answer was not understood")
	}
	l := Limits{CheckedAt: now, Windows: []Window{}, Plan: plan}
	seen := map[string]bool{}
	for _, b := range q.Buckets {
		if b.RemainingFraction == nil || b.ModelID == "" {
			continue
		}
		id := "gemini_" + scopeToken(b.ModelID)
		label := b.ModelID
		if t := strings.ToUpper(b.TokenType); t != "" && t != "REQUESTS" {
			id += "_" + scopeToken(t)
			label += " · " + strings.ToLower(t)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		w := Window{ID: id, Kind: KindOther, Label: label, UsedPercent: ClampPercent((1 - *b.RemainingFraction) * 100)}
		if t, err := time.Parse(time.RFC3339Nano, b.ResetTime); err == nil && t.Unix() > 0 {
			w.ResetsAt = t.UnixMilli()
		}
		l.Windows = append(l.Windows, w)
	}
	// The tightest first: what decides whether Gemini can be used now.
	sort.SliceStable(l.Windows, func(i, j int) bool { return l.Windows[i].UsedPercent > l.Windows[j].UsedPercent })
	return l, nil
}

// NoProjectError: Code Assist named no project for the sign-in, so its quota
// cannot be read (yet). Onboarded says whether the account has a tier.
type NoProjectError struct {
	Onboarded bool
	// Shape describes loadCodeAssist's answer for the hub log: its
	// top-level field names, the tier ids and the ineligibility reason
	// codes. No value of the account or the token.
	Shape string
	// UnsupportedClient: Google refused the client for a tier
	// (UNSUPPORTED_CLIENT); asking again soon would not change it.
	UnsupportedClient bool
}

func (e *NoProjectError) Error() string {
	if e.UnsupportedClient {
		return "Google does not report this sign-in's quota."
	}
	if e.Onboarded {
		return "Google reports this sign-in's quota only with a Google Cloud project set for Gemini."
	}
	return "Google does not report this sign-in's quota yet; it can once Gemini has run on this account."
}

// loadShape describes a loadCodeAssist answer without its values: the
// top-level field names, the ids of the tiers (free-tier, standard-tier, ...)
// and the ineligibility reason codes, all Google's own words.
func loadShape(raw []byte) string {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return "unreadable"
	}
	keys := make([]string, 0, len(top))
	for k := range top {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var t struct {
		CurrentTier *struct {
			ID string `json:"id"`
		} `json:"currentTier"`
		AllowedTiers []struct {
			ID        string `json:"id"`
			IsDefault bool   `json:"isDefault"`
		} `json:"allowedTiers"`
		IneligibleTiers []struct {
			ReasonCode string `json:"reasonCode"`
			TierID     string `json:"tierId"`
		} `json:"ineligibleTiers"`
	}
	_ = json.Unmarshal(raw, &t)
	// Only a code-like word is logged (letters, digits, _ . -); anything
	// else, which could be a value, becomes "?".
	word := func(s string) string {
		if s == "" || len(s) > 64 {
			return "?"
		}
		for _, r := range s {
			if !(r == '_' || r == '-' || r == '.' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
				return "?"
			}
		}
		return s
	}
	var b strings.Builder
	for i, k := range keys {
		keys[i] = word(k)
	}
	b.WriteString("fields=" + strings.Join(keys, ","))
	if t.CurrentTier != nil {
		b.WriteString(" currentTier=" + word(t.CurrentTier.ID))
	}
	for _, a := range t.AllowedTiers {
		b.WriteString(" allowed=" + word(a.ID))
		if a.IsDefault {
			b.WriteString("(default)")
		}
	}
	for _, i := range t.IneligibleTiers {
		b.WriteString(" ineligible=" + word(i.TierID) + ":" + word(i.ReasonCode))
	}
	return b.String()
}

// GeminiUserAgent is the User-Agent the Gemini CLI sends to Code Assist
// (packages/core/src/core/contentGenerator.ts: GeminiCLI/<version>/<model>
// (<platform>; <arch>; <surface>)). Code Assist decides by it which client
// asks: Go's default is refused for the free tier (UNSUPPORTED_CLIENT).
// version "" is a recent release.
func GeminiUserAgent(version string) string {
	if version == "" {
		version = "0.20.0"
	}
	return "GeminiCLI/" + version + "/gemini-2.5-pro (linux; x64; terminal)"
}

// geminiPost sends one Code Assist call.
func geminiPost(ctx context.Context, hc *http.Client, base, method, token, ua string, body any) ([]byte, error) {
	if base == "" {
		base = GeminiBaseURL
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+":"+method, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", ua)
	return do(hc, req)
}

// FetchGemini reads a Gemini CLI sign-in's quota the way the Gemini CLI
// does: loadCodeAssist names the account's Code Assist project (and its
// tier), retrieveUserQuota gives the buckets. base "" is GeminiBaseURL.
func FetchGemini(ctx context.Context, hc *http.Client, base, token, ua string, now int64) (Limits, error) {
	if ua == "" {
		ua = GeminiUserAgent("")
	}
	raw, err := geminiPost(ctx, hc, base, "loadCodeAssist", token, ua, map[string]any{
		"metadata": map[string]string{"ideType": "IDE_UNSPECIFIED", "platform": "PLATFORM_UNSPECIFIED", "pluginType": "GEMINI"},
	})
	if err != nil {
		return Limits{}, err
	}
	var load struct {
		Project     string `json:"cloudaicompanionProject"`
		CurrentTier *struct {
			Name string `json:"name"`
		} `json:"currentTier"`
		PaidTier *struct {
			Name string `json:"name"`
		} `json:"paidTier"`
	}
	if json.Unmarshal(raw, &load) != nil {
		return Limits{}, errors.New("usage: Gemini's answer was not understood")
	}
	if load.Project == "" {
		shape := loadShape(raw)
		return Limits{}, &NoProjectError{Onboarded: load.CurrentTier != nil, Shape: shape,
			UnsupportedClient: strings.Contains(shape, ":UNSUPPORTED_CLIENT")}
	}
	plan := ""
	switch {
	case load.PaidTier != nil && load.PaidTier.Name != "":
		plan = load.PaidTier.Name
	case load.CurrentTier != nil:
		plan = load.CurrentTier.Name
	}
	raw, err = geminiPost(ctx, hc, base, "retrieveUserQuota", token, ua, map[string]string{"project": load.Project})
	if err != nil {
		return Limits{}, err
	}
	return ParseGeminiQuota(raw, plan, now)
}
