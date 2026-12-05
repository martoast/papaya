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
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/vault"
)

type fake struct {
	t        *testing.T
	key      *rsa.PrivateKey
	srv      *httptest.Server
	now      time.Time
	forms    []url.Values
	token    func(f url.Values) (int, any)
	claims   func(c map[string]any)
	clientID string
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (f *fake) idToken(nonce string) string {
	c := map[string]any{"iss": Issuer, "sub": "user-1", "aud": f.clientID, "exp": f.now.Add(time.Hour).Unix(), "nonce": nonce, "email": "owner@example.com"}
	if f.claims != nil {
		f.claims(c)
	}
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1"})
	p, _ := json.Marshal(c)
	in := b64(h) + "." + b64(p)
	sum := sha256.Sum256([]byte(in))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	return in + "." + b64(sig)
}

func newFake(t *testing.T) (*fake, *Client) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{t: t, key: key, now: time.Unix(1_800_000_000, 0), clientID: "oaiapp_abc"}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.forms = append(f.forms, r.PostForm)
		status, body := f.token(r.PostForm)
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.forms = append(f.forms, r.PostForm)
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "k1", "n": b64(key.N.Bytes()), "e": "AQAB"}}})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	c := &Client{
		HTTP: f.srv.Client(), Now: func() time.Time { return f.now }, HostID: "0b7a1e9c-0000-4000-8000-000000000001", AgentName: "Papaya",
		Endpoints: Endpoints{Authorize: "https://auth.example/authorize", Token: f.srv.URL + "/token", Revoke: f.srv.URL + "/revoke", JWKS: f.srv.URL + "/jwks"},
	}
	return f, c
}

func back(a Attempt, q url.Values) string { return a.Redirect + "?" + q.Encode() }

func TestBeginAndComplete(t *testing.T) {
	f, c := newFake(t)
	a, err := c.Begin()
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(a.URL)
	q := u.Query()
	for k, want := range map[string]string{
		"client_id": "dynamic_agent_client", "agent_name_hint": "Papaya", "ext_agent_host_id": "urn:uuid:" + c.HostID,
		"response_type": "code", "scope": Scope, "resource": Resource, "code_challenge_method": "S256", "state": a.State, "nonce": a.Nonce, "redirect_uri": a.Redirect,
	} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	sum := sha256.Sum256([]byte(a.Verifier))
	if q.Get("code_challenge") != b64(sum[:]) || strings.Contains(a.URL, a.Verifier) {
		t.Error("the challenge is not the verifier's hash, or the verifier is in the link")
	}
	if !strings.HasPrefix(a.Redirect, "http://127.0.0.1:") {
		t.Errorf("redirect %s", a.Redirect)
	}
	if _, err := json.Marshal(a); err == nil {
		t.Error("an attempt marshalled")
	}

	f.token = func(form url.Values) (int, any) {
		return 200, map[string]any{"access_token": "AT", "refresh_token": "RT", "expires_in": 3600, "scope": Scope, "id_token": f.idToken(a.Nonce)}
	}
	good := back(a, url.Values{"state": {a.State}, "code": {"CODE"}, "client_id": {f.clientID}})
	si, err := c.Complete(context.Background(), a, "  "+good+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if si.ClientID != f.clientID || si.AccessToken != "AT" || si.RefreshToken != "RT" || si.Subject != "user-1" || si.Email != "owner@example.com" ||
		si.ExpiresAt != f.now.Add(time.Hour).UnixMilli() {
		t.Fatalf("sign-in fields are wrong")
	}
	form := f.forms[0]
	if form.Get("grant_type") != "authorization_code" || form.Get("code") != "CODE" || form.Get("code_verifier") != a.Verifier ||
		form.Get("redirect_uri") != a.Redirect || form.Get("client_id") != f.clientID || form.Get("resource") != Resource {
		t.Errorf("exchange form: %v", form)
	}
	if s := fmt.Sprintf("%v %+v", si, si); strings.Contains(s, "AT") || strings.Contains(s, "RT") {
		t.Errorf("a sign-in prints its tokens: %s", s)
	}
}

func TestCompleteRefuses(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		q      func(a Attempt, f *fake) url.Values
		pasted func(a Attempt) string
		claims func(c map[string]any)
		answer func(m map[string]any)
		late   bool
		want   error
	}{
		"another state": {q: func(a Attempt, f *fake) url.Values {
			return url.Values{"state": {"x"}, "code": {"c"}, "client_id": {f.clientID}}
		}, want: ErrNotOurs},
		"another address": {pasted: func(a Attempt) string {
			return "https://evil.example/auth/callback?state=" + a.State + "&code=c&client_id=oaiapp_abc"
		}, want: ErrNotOurs},
		"another port": {pasted: func(a Attempt) string {
			return "http://127.0.0.1:1/auth/callback?state=" + a.State + "&code=c&client_id=oaiapp_abc"
		}, want: ErrNotOurs},
		"declined": {q: func(a Attempt, f *fake) url.Values { return url.Values{"state": {a.State}, "error": {"access_denied"}} }, want: ErrDeclined},
		"no registration": {q: func(a Attempt, f *fake) url.Values {
			return url.Values{"state": {a.State}, "code": {"c"}, "client_id": {"app_other"}}
		}, want: ErrRefused},
		"too late":       {late: true, want: ErrExpired},
		"wrong nonce":    {claims: func(c map[string]any) { c["nonce"] = "other" }, want: ErrRefused},
		"wrong audience": {claims: func(c map[string]any) { c["aud"] = "oaiapp_other" }, want: ErrRefused},
		"wrong issuer":   {claims: func(c map[string]any) { c["iss"] = "https://evil.example" }, want: ErrRefused},
		"expired id":     {claims: func(c map[string]any) { c["exp"] = 1 }, want: ErrRefused},
		"scope missing":  {answer: func(m map[string]any) { m["scope"] = "openid profile" }, want: ErrRefused},
		"no refresh":     {answer: func(m map[string]any) { delete(m, "refresh_token") }, want: ErrRefused},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := newFake(t)
			a, _ := c.Begin()
			f.claims = tc.claims
			f.token = func(url.Values) (int, any) {
				m := map[string]any{"access_token": "AT", "refresh_token": "RT", "expires_in": 3600, "scope": Scope, "id_token": f.idToken(a.Nonce)}
				if tc.answer != nil {
					tc.answer(m)
				}
				return 200, m
			}
			pasted := back(a, url.Values{"state": {a.State}, "code": {"c"}, "client_id": {f.clientID}})
			if tc.q != nil {
				pasted = back(a, tc.q(a, f))
			}
			if tc.pasted != nil {
				pasted = tc.pasted(a)
			}
			if tc.late {
				f.now = f.now.Add(AttemptTTL + time.Second)
			}
			if _, err := c.Complete(ctx, a, pasted); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("a forged signature", func(t *testing.T) {
		f, c := newFake(t)
		a, _ := c.Begin()
		other, _ := rsa.GenerateKey(rand.Reader, 2048)
		real := f.key
		f.token = func(url.Values) (int, any) {
			f.key = other
			tok := f.idToken(a.Nonce)
			f.key = real
			return 200, map[string]any{"access_token": "AT", "refresh_token": "RT", "expires_in": 3600, "scope": Scope, "id_token": tok}
		}
		if _, err := c.Complete(ctx, a, back(a, url.Values{"state": {a.State}, "code": {"c"}, "client_id": {f.clientID}})); !errors.Is(err, ErrRefused) {
			t.Fatalf("a forged identity was accepted: %v", err)
		}
	})
}

func TestRefreshOutcomes(t *testing.T) {
	ctx := context.Background()
	st := vault.Stored{ClientID: "oaiapp_abc", RefreshToken: "RT-secret"}
	for name, tc := range map[string]struct {
		status int
		body   any
		want   vault.Outcome
	}{
		"rotated":       {200, map[string]any{"access_token": "A2", "refresh_token": "R2", "expires_in": 60}, vault.Rotated},
		"reused":        {400, map[string]any{"error": "refresh_token_reused"}, vault.Rejected},
		"invalid grant": {401, map[string]any{"error": map[string]any{"code": "invalid_grant"}}, vault.Rejected},
		"busy":          {503, map[string]any{}, vault.NotRotated},
		"rate limited":  {429, map[string]any{}, vault.NotRotated},
		"server error":  {500, map[string]any{}, vault.Unknown},
		"odd 400":       {400, map[string]any{"error": "something_else"}, vault.Unknown},
		"empty 200":     {200, map[string]any{}, vault.Unknown},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := newFake(t)
			f.token = func(url.Values) (int, any) { return tc.status, tc.body }
			rot, err := c.Refresh(ctx, st)
			if rot.Outcome != tc.want {
				t.Fatalf("outcome %v, want %v (%v)", rot.Outcome, tc.want, err)
			}
			if err != nil && strings.Contains(err.Error(), "RT-secret") {
				t.Fatalf("the error holds the token: %v", err)
			}
			if tc.want == vault.Rotated && (rot.AccessToken != "A2" || rot.RefreshToken != "R2" || rot.ExpiresAt != f.now.Add(time.Minute).UnixMilli()) {
				t.Fatalf("rotation fields are wrong")
			}
			if g := f.forms[0]; g.Get("grant_type") != "refresh_token" || g.Get("client_id") != "oaiapp_abc" || g.Get("refresh_token") != "RT-secret" || g.Get("resource") != Resource {
				t.Errorf("form %v", g)
			}
		})
	}
	t.Run("no connection", func(t *testing.T) {
		f, c := newFake(t)
		f.srv.Close()
		rot, err := c.Refresh(ctx, st)
		if rot.Outcome != vault.NotRotated || err == nil || strings.Contains(err.Error(), "RT-secret") {
			t.Fatalf("outcome %v err %v", rot.Outcome, err)
		}
	})
	t.Run("the answer never comes", func(t *testing.T) {
		f, c := newFake(t)
		f.token = func(url.Values) (int, any) { panic(http.ErrAbortHandler) }
		if rot, _ := c.Refresh(ctx, st); rot.Outcome != vault.Unknown {
			t.Fatalf("outcome %v", rot.Outcome)
		}
	})
}

func TestRevokeAndProvider(t *testing.T) {
	f, c := newFake(t)
	if !c.Revoke(context.Background(), vault.Stored{ClientID: "oaiapp_abc", RefreshToken: "RT"}) {
		t.Fatal("not confirmed")
	}
	if g := f.forms[0]; g.Get("token") != "RT" || g.Get("token_type_hint") != "refresh_token" || g.Get("client_id") != "oaiapp_abc" {
		t.Errorf("form %v", g)
	}
	p := Provider("/home/dev/.papaya/bin/papaya-runner", []string{"token", "/run/user/1000/papaya/t_1.sock"})
	if len(p) != 3 || p[0] != `model_provider="openai_token_sharing"` ||
		!strings.Contains(p[1], `auth={command="/home/dev/.papaya/bin/papaya-runner",args=["token","/run/user/1000/papaya/t_1.sock"],`) ||
		!strings.Contains(p[1], `requires_openai_auth=false`) {
		t.Errorf("provider config: %q", p)
	}
}
