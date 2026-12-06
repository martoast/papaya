// Package gemini holds the hub's Google OAuth token lifecycle for Antigravity
// CLI (`agy acp`) team accounts: importing an existing CLI sign-in, validating
// it with a live refresh, and refreshing short-lived access tokens against
// Google's OAuth token endpoint.
//
// Client credentials (PAPAYA_GEMINI_OAUTH_CLIENT_ID / SECRET) live only in the
// hub's private environment; they are never committed or logged.
package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/vault"
)

const (
	DefaultTokenURL = "https://oauth2.googleapis.com/token"
	maxBody         = 1 << 20
)

// Client refreshes Google OAuth tokens for Antigravity CLI accounts.
type Client struct {
	HTTP         *http.Client
	TokenURL     string
	ClientID     string
	ClientSecret string
	Now          func() time.Time
}

// SignIn is a validated Gemini / Antigravity CLI sign-in ready for the vault.
type SignIn struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    int64 // unix ms
	Email        string
}

func (SignIn) String() string   { return "[secret]" }
func (SignIn) GoString() string { return "[secret]" }
func (SignIn) MarshalJSON() ([]byte, error) {
	return nil, errors.New("gemini: a sign-in is never marshalled")
}

// cliTokenFile is the schema of ~/.gemini/antigravity-cli/antigravity-oauth-token.
type cliTokenFile struct {
	Token struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
		Expiry       string `json:"expiry"`
		ExpiresIn    int64  `json:"expires_in"`
	} `json:"token"`
	AuthMethod   string `json:"auth_method"`
	IDTokenEmail string `json:"id_token_email"`
}

// ImportCLIToken parses an antigravity-oauth-token file, validates it with one
// live refresh against Google's token endpoint, and returns the fresh SignIn.
func (c *Client) ImportCLIToken(ctx context.Context, raw []byte) (SignIn, error) {
	var f cliTokenFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return SignIn{}, errors.New("gemini: the token file could not be parsed")
	}
	rt := strings.TrimSpace(f.Token.RefreshToken)
	if rt == "" {
		return SignIn{}, errors.New("gemini: the token file has no refresh token")
	}
	rot, err := c.Refresh(ctx, vault.Stored{RefreshToken: rt})
	if err != nil {
		return SignIn{}, err
	}
	if rot.Outcome != vault.Rotated || rot.AccessToken == "" {
		return SignIn{}, errors.New("gemini: Google did not return a usable access token")
	}
	newRT := rot.RefreshToken
	if newRT == "" {
		newRT = rt
	}
	return SignIn{
		AccessToken:  rot.AccessToken,
		RefreshToken: newRT,
		ExpiresAt:    rot.ExpiresAt,
		Email:        strings.TrimSpace(f.IDTokenEmail),
	}, nil
}

var rejected = map[string]bool{
	"invalid_grant":       true,
	"invalid_client":      true,
	"unauthorized_client": true,
}

// Refresh implements vault.Refresher against Google's OAuth token endpoint.
// Google normally keeps the existing refresh token (returns no new one), so
// Rotation.RefreshToken preserves st.RefreshToken when omitted.
func (c *Client) Refresh(ctx context.Context, st vault.Stored) (vault.Rotation, error) {
	if c.ClientID == "" || c.ClientSecret == "" {
		return vault.Rotation{Outcome: vault.NotRotated}, errors.New("gemini: hub is missing PAPAYA_GEMINI_OAUTH_CLIENT_ID / SECRET")
	}
	if st.RefreshToken == "" {
		return vault.Rotation{Outcome: vault.Rejected}, errors.New("gemini: the stored sign-in has no refresh token")
	}
	endpoint := c.TokenURL
	if endpoint == "" {
		endpoint = DefaultTokenURL
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	issued := now()
	tr, status, oerr, err := c.post(ctx, endpoint, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {c.ClientID},
		"client_secret": {c.ClientSecret},
		"refresh_token": {st.RefreshToken},
	})
	var notSent *notSentError
	switch {
	case errors.As(err, &notSent):
		return vault.Rotation{Outcome: vault.NotRotated}, err
	case err != nil:
		return vault.Rotation{Outcome: vault.Unknown}, err
	case status == http.StatusOK && tr.AccessToken != "" && tr.ExpiresIn > 0:
		rt := tr.RefreshToken
		if rt == "" {
			rt = st.RefreshToken
		}
		return vault.Rotation{
			Outcome:      vault.Rotated,
			AccessToken:  tr.AccessToken,
			RefreshToken: rt,
			ExpiresAt:    issued.Add(time.Duration(tr.ExpiresIn) * time.Second).UnixMilli(),
		}, nil
	case status == http.StatusTooManyRequests || status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout:
		return vault.Rotation{Outcome: vault.NotRotated}, fmt.Errorf("gemini: Google sign-in is unavailable for the moment (%d)", status)
	case status >= 400 && status < 500 && rejected[oerr]:
		return vault.Rotation{Outcome: vault.Rejected}, fmt.Errorf("gemini: the sign-in is no longer valid (%s)", oerr)
	}
	return vault.Rotation{Outcome: vault.Unknown}, fmt.Errorf("gemini: Google returned an answer that could not be used (%d %s)", status, clip(oerr, 80))
}

type tokenAnswer struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	TokenType    string `json:"token_type"`
}

type notSentError struct{ err error }

func (e *notSentError) Error() string { return "no connection to Google sign-in: " + e.err.Error() }
func (e *notSentError) Unwrap() error { return e.err }

func (c *Client) post(ctx context.Context, endpoint string, form url.Values) (tr tokenAnswer, status int, oerr string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return tr, 0, "", &notSentError{errors.New("bad endpoint")}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return tr, 0, "", &notSentError{errors.New("could not connect")}
		}
		var dns *net.DNSError
		if errors.As(err, &dns) {
			return tr, 0, "", &notSentError{errors.New("could not resolve the address")}
		}
		return tr, 0, "", errors.New("gemini: the request was sent and no answer was read")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return tr, resp.StatusCode, "", errors.New("gemini: the answer could not be read")
	}
	_ = json.Unmarshal(body, &tr)
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil {
		oerr = e.Error
	}
	return tr, resp.StatusCode, oerr, nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
