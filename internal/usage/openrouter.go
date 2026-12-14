package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// DriverOpenRouter is an OpenRouter key (a Claude account whose chats run
// against openrouter.ai): its reading is its credit, never Anthropic's usage
// endpoint, which must never see this key.
const DriverOpenRouter = "openrouter"

// OpenRouterCreditsURL is OpenRouter's credit balance for a key.
const OpenRouterCreditsURL = "https://openrouter.ai/api/v1/credits"

// OpenRouterCredits is OpenRouter's own credits page.
var OpenRouterCredits = External{Label: "OpenRouter credits", URL: "https://openrouter.ai/settings/credits"}

// openRouterNoCredit is said when the account has no credit: only the free
// models run.
const openRouterNoCredit = "No credit yet: only the free models run. Add credit on OpenRouter."

// FetchOpenRouter reads a key's credit: one window, "Credit", the share of
// what was bought that is spent. url "" is OpenRouterCreditsURL. The error
// never quotes the key or the answer's body.
func FetchOpenRouter(ctx context.Context, hc *http.Client, url, key string, now int64) (Limits, error) {
	if url == "" {
		url = OpenRouterCreditsURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Limits{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	raw, err := do(hc, req)
	if err != nil {
		return Limits{}, err
	}
	return ParseOpenRouterCredits(raw, now)
}

// ParseOpenRouterCredits reads /api/v1/credits: {data: {total_credits,
// total_usage}} in dollars.
func ParseOpenRouterCredits(raw []byte, now int64) (Limits, error) {
	var body struct {
		Data struct {
			Total *float64 `json:"total_credits"`
			Used  *float64 `json:"total_usage"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &body) != nil || body.Data.Total == nil || body.Data.Used == nil {
		return Limits{}, fmt.Errorf("usage: OpenRouter's credit answer was not understood")
	}
	ext := OpenRouterCredits
	total, used := *body.Data.Total, *body.Data.Used
	if total <= 0 {
		return Limits{CheckedAt: now, Windows: []Window{}, External: &ext,
			Unavailable: &Unavailable{Reason: ReasonUnsupported, Message: openRouterNoCredit}}, nil
	}
	pct := min(100, max(0, used/total*100))
	return Limits{CheckedAt: now, External: &ext, Windows: []Window{{
		ID: "credit", Kind: "credit", Label: fmt.Sprintf("Credit ($%.2f of $%.2f left)", max(0, total-used), total), UsedPercent: pct,
	}}}, nil
}
