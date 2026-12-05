// Package chatgpt is the hub's own ChatGPT sign-in for Codex
// (docs/chat/19-providers.md, 19.13): OpenAI's agent client registration,
// authorization code with PKCE. The hub signs in itself; no CLI's stored
// sign-in is read or copied.
//
// The flow has no device code (the provider offers none) and the hub is not
// reachable from the person's browser at a loopback address, so it is the
// "paste the address back" form: Begin gives a link, the person signs in and
// is sent to http://127.0.0.1:<port>/auth/callback?..., which does not load,
// and pastes that address into Papaya. Complete checks it and exchanges the
// code.
//
// What comes back is a token for https://api.openai.com/v1 with the scope
// chatgpt.tokens.use.direct. Codex uses it through a model provider whose
// auth is a command (Provider), not through its own ChatGPT login.
package chatgpt

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/vault"
)

const (
	Issuer        = "https://auth.openai.com"
	Resource      = "https://api.openai.com/v1"
	Scope         = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
	RequiredScope = "chatgpt.tokens.use.direct"
	// AttemptTTL is how long a started sign-in may be completed.
	AttemptTTL = 10 * time.Minute

	firstClient  = "dynamic_agent_client" // asks the provider to register this install
	clientPrefix = "oaiapp_"              // what a registration's id looks like
	maxBody      = 1 << 20
)

// Endpoints of the provider. Default is the real one.
type Endpoints struct {
	Authorize, Token, Revoke, JWKS string
}

var Default = Endpoints{
	Authorize: Issuer + "/api/accounts/authorize",
	Token:     Issuer + "/api/accounts/oauth/token",
	Revoke:    Issuer + "/api/accounts/oauth/revoke",
	JWKS:      Issuer + "/.well-known/jwks.json",
}

// Client talks to the provider.
type Client struct {
	HTTP      *http.Client
	Endpoints Endpoints
	Now       func() time.Time
	// HostID identifies this hub to the provider, stable across sign-ins: a
	// UUID. AgentName is shown to the person on the consent page.
	HostID    string
	AgentName string
}

// Attempt is one started sign-in. It holds the PKCE verifier: keep it in
// memory, bound to the person who started it, and never send it to a page.
type Attempt struct {
	URL       string // the link the person opens
	Redirect  string
	State     string
	Nonce     string
	Verifier  string
	StartedAt time.Time
}

func (Attempt) String() string   { return "[sign-in attempt]" }
func (Attempt) GoString() string { return "[sign-in attempt]" }

// SignIn is a completed sign-in.
type SignIn struct {
	ClientID     string
	AccessToken  string
	RefreshToken string
	ExpiresAt    int64 // unix ms
	Subject      string
	Email        string
}

func (SignIn) String() string   { return "[secret]" }
func (SignIn) GoString() string { return "[secret]" }
func (SignIn) MarshalJSON() ([]byte, error) {
	return nil, errors.New("chatgpt: a sign-in is never marshalled")
}
func (Attempt) MarshalJSON() ([]byte, error) {
	return nil, errors.New("chatgpt: an attempt is never marshalled")
}

var (
	ErrExpired  = errors.New("chatgpt: this sign-in was started too long ago; start again")
	ErrNotOurs  = errors.New("chatgpt: that address does not belong to this sign-in")
	ErrDeclined = errors.New("chatgpt: the sign-in was declined")
	ErrRefused  = errors.New("chatgpt: ChatGPT did not accept this sign-in")
)

func token(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Begin starts a sign-in.
func (c *Client) Begin() (Attempt, error) {
	if c.HostID == "" || c.AgentName == "" {
		return Attempt{}, errors.New("chatgpt: the client needs a host id and an agent name")
	}
	state, err := token(32)
	if err != nil {
		return Attempt{}, err
	}
	nonce, _ := token(32)
	verifier, err := token(64)
	if err != nil {
		return Attempt{}, err
	}
	var pb [2]byte
	if _, err := rand.Read(pb[:]); err != nil {
		return Attempt{}, err
	}
	// Nothing listens there: the address only has to come back unchanged.
	port := 49152 + (int(pb[0])<<8|int(pb[1]))%16384
	a := Attempt{
		Redirect: fmt.Sprintf("http://127.0.0.1:%d/auth/callback", port),
		State:    state, Nonce: nonce, Verifier: verifier, StartedAt: c.Now(),
	}
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id":             {firstClient},
		"agent_name_hint":       {c.AgentName},
		"ext_agent_host_id":     {"urn:uuid:" + c.HostID},
		"response_type":         {"code"},
		"redirect_uri":          {a.Redirect},
		"scope":                 {Scope},
		"resource":              {Resource},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge_method": {"S256"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
	}
	a.URL = c.Endpoints.Authorize + "?" + q.Encode()
	return a, nil
}

// Complete takes the address the person was sent back to and finishes the
// sign-in: the state must be this attempt's, the code is exchanged, and the
// identity token is verified (signature, issuer, audience, expiry, nonce).
func (c *Client) Complete(ctx context.Context, a Attempt, pasted string) (SignIn, error) {
	if c.Now().Sub(a.StartedAt) > AttemptTTL {
		return SignIn{}, ErrExpired
	}
	u, err := url.Parse(strings.TrimSpace(pasted))
	want, _ := url.Parse(a.Redirect)
	if err != nil || u.Scheme != want.Scheme || u.Host != want.Host || u.Path != want.Path {
		return SignIn{}, ErrNotOurs
	}
	q := u.Query()
	if a.State == "" || q.Get("state") != a.State {
		return SignIn{}, ErrNotOurs
	}
	if e := q.Get("error"); e != "" {
		if e == "access_denied" {
			return SignIn{}, ErrDeclined
		}
		return SignIn{}, fmt.Errorf("%w (%s)", ErrRefused, clip(e, 80))
	}
	code, clientID := q.Get("code"), q.Get("client_id")
	if code == "" || !strings.HasPrefix(clientID, clientPrefix) || len(clientID) > 200 {
		return SignIn{}, fmt.Errorf("%w: the registration is incomplete; start again", ErrRefused)
	}
	issued := c.Now()
	tr, status, oerr, err := c.post(ctx, c.Endpoints.Token, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code},
		"code_verifier": {a.Verifier}, "redirect_uri": {a.Redirect}, "resource": {Resource},
	})
	if err != nil {
		return SignIn{}, fmt.Errorf("chatgpt: the sign-in could not be completed: %w", err)
	}
	if status != http.StatusOK || tr.AccessToken == "" || tr.RefreshToken == "" || tr.ExpiresIn <= 0 || tr.IDToken == "" {
		return SignIn{}, fmt.Errorf("%w (%d %s)", ErrRefused, status, clip(oerr, 80))
	}
	if !strings.Contains(" "+tr.Scope+" ", " "+RequiredScope+" ") {
		return SignIn{}, fmt.Errorf("%w: it was not allowed to be used by an agent (scope %s missing)", ErrRefused, RequiredScope)
	}
	claims, err := c.verifyIDToken(ctx, tr.IDToken, clientID)
	if err != nil {
		return SignIn{}, err
	}
	if claims.Nonce != a.Nonce || claims.Sub == "" {
		return SignIn{}, fmt.Errorf("%w: the identity does not belong to this sign-in", ErrRefused)
	}
	return SignIn{
		ClientID: clientID, AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken,
		ExpiresAt: issued.Add(time.Duration(tr.ExpiresIn) * time.Second).UnixMilli(),
		Subject:   claims.Sub, Email: claims.Email,
	}, nil
}

// rejected are the provider's words for a refresh token that is no longer
// good.
var rejected = map[string]bool{
	"invalid_grant": true, "invalid_refresh_token": true, "token_expired": true,
	"refresh_token_expired": true, "refresh_token_invalidated": true, "refresh_token_reused": true,
}

// Refresh is a vault.Refresher. Its outcome says what is known about the
// stored refresh token afterwards:
//
//   - no connection was made, or the provider turned the request away before
//     handling it (429, 502, 503, 504): NotRotated, the stored one is good;
//   - the provider answered with tokens: Rotated;
//   - the provider said the refresh token is no longer good: Rejected;
//   - anything else (the request went out and no usable answer was read):
//     Unknown, and the vault asks for a new sign-in.
func (c *Client) Refresh(ctx context.Context, st vault.Stored) (vault.Rotation, error) {
	if st.ClientID == "" || st.RefreshToken == "" {
		return vault.Rotation{Outcome: vault.Rejected}, errors.New("chatgpt: the stored sign-in is incomplete")
	}
	issued := c.Now()
	tr, status, oerr, err := c.post(ctx, c.Endpoints.Token, url.Values{
		"grant_type": {"refresh_token"}, "client_id": {st.ClientID},
		"refresh_token": {st.RefreshToken}, "resource": {Resource},
	})
	var notSent *notSentError
	switch {
	case errors.As(err, &notSent):
		return vault.Rotation{Outcome: vault.NotRotated}, err
	case err != nil:
		return vault.Rotation{Outcome: vault.Unknown}, err
	case status == http.StatusOK && tr.AccessToken != "" && tr.ExpiresIn > 0:
		return vault.Rotation{
			Outcome: vault.Rotated, AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken,
			ExpiresAt: issued.Add(time.Duration(tr.ExpiresIn) * time.Second).UnixMilli(),
		}, nil
	case status == http.StatusTooManyRequests || status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout:
		return vault.Rotation{Outcome: vault.NotRotated}, fmt.Errorf("chatgpt: sign-in is unavailable for the moment (%d)", status)
	case status >= 400 && status < 500 && rejected[oerr]:
		return vault.Rotation{Outcome: vault.Rejected}, fmt.Errorf("chatgpt: the sign-in is no longer valid (%s)", oerr)
	}
	return vault.Rotation{Outcome: vault.Unknown}, fmt.Errorf("chatgpt: an answer that could not be used (%d %s)", status, clip(oerr, 80))
}

// Revoke asks the provider to end a sign-in. It reports whether the provider
// confirmed it.
func (c *Client) Revoke(ctx context.Context, st vault.Stored) bool {
	if c.Endpoints.Revoke == "" || st.RefreshToken == "" {
		return false
	}
	_, status, _, err := c.post(ctx, c.Endpoints.Revoke, url.Values{
		"token": {st.RefreshToken}, "token_type_hint": {"refresh_token"}, "client_id": {st.ClientID},
	})
	return err == nil && status == http.StatusOK
}

type tokenAnswer struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

// notSentError is a request that certainly did not reach the provider.
type notSentError struct{ err error }

func (e *notSentError) Error() string { return "no connection to ChatGPT sign-in: " + e.err.Error() }
func (e *notSentError) Unwrap() error { return e.err }

// post sends a form and reads the answer. oerr is the provider's error code,
// when it gave one. Neither the form nor the answer's body is ever part of
// an error.
func (c *Client) post(ctx context.Context, endpoint string, form url.Values) (tr tokenAnswer, status int, oerr string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return tr, 0, "", &notSentError{errors.New("bad endpoint")}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return tr, 0, "", &notSentError{errors.New("could not connect")}
		}
		var dns *net.DNSError
		if errors.As(err, &dns) {
			return tr, 0, "", &notSentError{errors.New("could not resolve the address")}
		}
		return tr, 0, "", errors.New("chatgpt: the request was sent and no answer was read")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return tr, resp.StatusCode, "", errors.New("chatgpt: the answer could not be read")
	}
	var e struct {
		Error any `json:"error"`
	}
	json.Unmarshal(body, &tr)
	if json.Unmarshal(body, &e) == nil {
		switch v := e.Error.(type) {
		case string:
			oerr = v
		case map[string]any:
			oerr, _ = v["code"].(string)
		}
	}
	return tr, resp.StatusCode, oerr, nil
}

type idClaims struct {
	Iss   string `json:"iss"`
	Sub   string `json:"sub"`
	Aud   any    `json:"aud"`
	Exp   int64  `json:"exp"`
	Nonce string `json:"nonce"`
	Email string `json:"email"`
}

// verifyIDToken checks an RS256 identity token against the provider's keys.
func (c *Client) verifyIDToken(ctx context.Context, tok, audience string) (idClaims, error) {
	bad := func(why string) (idClaims, error) {
		return idClaims{}, fmt.Errorf("%w: the identity could not be verified (%s)", ErrRefused, why)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return bad("shape")
	}
	var hdr struct{ Alg, Kid string }
	hb, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	pb, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	sig, err3 := base64.RawURLEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || json.Unmarshal(hb, &hdr) != nil || hdr.Alg != "RS256" {
		return bad("header")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoints.JWKS, nil)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return bad("keys unreachable")
	}
	defer resp.Body.Close()
	var set struct {
		Keys []struct{ Kty, Kid, N, E, Use string }
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&set) != nil {
		return bad("keys unreadable")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	ok := false
	for _, k := range set.Keys {
		if k.Kty != "RSA" || (hdr.Kid != "" && k.Kid != hdr.Kid) {
			continue
		}
		nb, e1 := base64.RawURLEncoding.DecodeString(k.N)
		eb, e2 := base64.RawURLEncoding.DecodeString(k.E)
		if e1 != nil || e2 != nil || len(nb) < 256 || len(eb) == 0 || len(eb) > 4 {
			continue
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(new(big.Int).SetBytes(eb).Int64())}
		if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil {
			ok = true
			break
		}
	}
	if !ok {
		return bad("signature")
	}
	var cl idClaims
	if json.Unmarshal(pb, &cl) != nil {
		return bad("claims")
	}
	audOK := false
	switch a := cl.Aud.(type) {
	case string:
		audOK = a == audience
	case []any:
		for _, x := range a {
			if s, _ := x.(string); s == audience {
				audOK = true
			}
		}
	}
	switch {
	case cl.Iss != Issuer:
		return bad("issuer")
	case !audOK:
		return bad("audience")
	case cl.Exp <= c.Now().Unix():
		return bad("expired")
	}
	return cl, nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Provider is the Codex configuration that makes it use a token handed out
// by a command instead of its own sign-in: the -c values, in order. command
// and args run on the machine, as the agent's account, and must print the
// access token. The provider id is stored in Codex's session files and must
// not change, or a session cannot be resumed.
func Provider(command string, args []string) []string {
	cj, _ := json.Marshal(command)
	aj, _ := json.Marshal(args)
	return []string{
		`model_provider="openai_token_sharing"`,
		`model_providers.openai_token_sharing={name="OpenAI Token Sharing",base_url="` + Resource +
			`",model_catalog_url="` + Resource + `/models",wire_api="responses",requires_openai_auth=false,supports_websockets=false,auth={command=` +
			string(cj) + `,args=` + string(aj) + `,timeout_ms=80000,refresh_interval_ms=30000}}`,
		"features.api_key_model_discovery=true",
	}
}
