package httpapi_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/vault"
	"github.com/martoast/papaya/internal/vault/chatgpt"
)

// fakeOpenAI answers the token and key endpoints of a ChatGPT sign-in.
type fakeOpenAI struct {
	srv   *httptest.Server
	key   *rsa.PrivateKey
	now   func() time.Time
	nonce string
	mu    sync.Mutex
	posts []url.Values
}

func newFakeOpenAI(t *testing.T, now func() time.Time) *fakeOpenAI {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	f := &fakeOpenAI{key: key, now: now}
	enc := base64.RawURLEncoding.EncodeToString
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		f.posts = append(f.posts, r.PostForm)
		f.mu.Unlock()
		h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k"})
		p, _ := json.Marshal(map[string]any{"iss": chatgpt.Issuer, "sub": "user-1", "aud": "oaiapp_x", "exp": now().Add(time.Hour).Unix(), "nonce": f.nonce, "email": "alexander@example.com"})
		in := enc(h) + "." + enc(p)
		sum := sha256.Sum256([]byte(in))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		json.NewEncoder(w).Encode(map[string]any{"access_token": "ACCESS-TOKEN-SECRET", "refresh_token": "REFRESH-TOKEN-SECRET", "expires_in": 3600, "scope": chatgpt.Scope, "id_token": in + "." + enc(sig)})
	})
	mux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "k", "n": enc(key.N.Bytes()), "e": "AQAB"}}})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func TestProviderAccounts(t *testing.T) {
	var clock func() time.Time
	now := func() time.Time { return clock() }
	open := newFakeOpenAI(t, now)
	dir := filepath.Join(t.TempDir(), "vault")
	v, err := vault.Open(dir, vault.Options{Now: func() int64 { return now().UnixMilli() }})
	require.NoError(t, err)
	t.Cleanup(func() { v.Close() })
	var revoked [][]vault.Holder
	opts := &httpapi.AccountOptions{
		Vault: v,
		ChatGPT: &chatgpt.Client{
			HTTP: open.srv.Client(), Now: now, HostID: "0b7a1e9c-0000-4000-8000-000000000001", AgentName: "Papaya",
			Endpoints: chatgpt.Endpoints{Authorize: "https://auth.example/authorize", Token: open.srv.URL + "/token", Revoke: open.srv.URL + "/revoke", JWKS: open.srv.URL + "/jwks"},
		},
		Revoked: func(_ context.Context, h []vault.Holder) { revoked = append(revoked, h) },
	}
	f := newChatFix(t, fixOpts{providerAccounts: opts})
	clock = f.clock.Now
	phone := f.bootstrap()

	do := func(id ident, method, path string, body any, cookie string) (int, string) {
		code, out, _ := f.call(id, method, path, body, cookie)
		return code, string(out)
	}
	start := map[string]string{"driver": "codex", "label": "ChatGPT Plus"}

	// Only the owner, only a person's enrolled device with a session.
	for name, c := range map[string]struct {
		id     ident
		cookie string
	}{"a member": {alicePhone, ""}, "a worker": {rootBox, ""}, "a worker with the phone's cookie": {rootBox, phone}, "the phone without a session": {rootPhone, ""}} {
		code, out := do(c.id, "POST", "/api/chat/accounts/signin", start, c.cookie)
		require.Equalf(t, http.StatusForbidden, code, "%s: %s", name, out)
	}
	code, out := do(alicePhone, "GET", "/api/chat/accounts", nil, "")
	require.Equal(t, http.StatusForbidden, code, out)

	// Start: a link, and nothing of the attempt's secrets.
	code, out = do(rootPhone, "POST", "/api/chat/accounts/signin", start, phone)
	require.Equalf(t, http.StatusOK, code, "%s", out)
	var st struct {
		Attempt, URL string
		ExpiresAt    int64
	}
	require.NoError(t, json.Unmarshal([]byte(out), &st))
	u, err := url.Parse(st.URL)
	require.NoError(t, err)
	q := u.Query()
	require.Equal(t, "dynamic_agent_client", q.Get("client_id"))
	open.nonce = q.Get("nonce")
	back := q.Get("redirect_uri") + "?" + url.Values{"state": {q.Get("state")}, "code": {"CODE"}, "client_id": {"oaiapp_x"}}.Encode()

	// Another device of the owner cannot finish it; nor can a wrong address.
	other := ident{root, "nRootLaptop", "rootlaptop"}
	code, _ = do(other, "POST", "/api/chat/accounts/signin/"+st.Attempt, map[string]string{"address": back}, phone)
	require.NotEqual(t, http.StatusOK, code)
	require.Empty(t, v.List())

	code, out = do(rootPhone, "POST", "/api/chat/accounts/signin/"+st.Attempt, map[string]string{"address": back}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", out)
	var in vault.Info
	require.NoError(t, json.Unmarshal([]byte(out), &in))
	require.Equal(t, "codex", in.Driver)
	require.Equal(t, "ChatGPT Plus", in.Label)
	require.Equal(t, "a…@example.com", in.Identity)
	require.True(t, in.AllMachines, "a new account is for every machine of the team")
	require.Empty(t, in.Excluded)
	require.NotContains(t, out, "SECRET")

	// The attempt is spent.
	code, _ = do(rootPhone, "POST", "/api/chat/accounts/signin/"+st.Attempt, map[string]string{"address": back}, phone)
	require.Equal(t, http.StatusNotFound, code)

	// Listing shows no secret.
	code, out = do(rootPhone, "GET", "/api/chat/accounts", nil, phone)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, out, in.ID)
	require.NotContains(t, out, "SECRET")

	// Grants: a configured machine only; a worker cannot grant.
	path := "/api/chat/accounts/" + in.ID + "/machines/"
	code, _ = do(rootBox, "PUT", path+"box", nil, phone)
	require.Equal(t, http.StatusForbidden, code)
	code, out = do(rootPhone, "PUT", path+"nowhere", nil, phone)
	require.Equalf(t, http.StatusBadRequest, code, "%s", out)
	code, out = do(rootPhone, "PUT", path+"box.tail0000.ts.net", nil, phone)
	require.Equalf(t, http.StatusOK, code, "%s", out)
	require.True(t, v.List()[0].Allowed("box"), "on for every machine of the team")
	require.Empty(t, v.List()[0].Excluded)

	// A process holds it; taking the grant away names it for stopping.
	h := vault.Holder{Account: in.ID, Machine: "box", Thread: "t1", Proc: "p1"}
	cred, err := v.Issue(context.Background(), h, 0, nil)
	require.NoError(t, err)
	require.Equal(t, "ACCESS-TOKEN-SECRET", cred.AccessToken)
	code, out = do(rootPhone, "DELETE", path+"box", nil, phone)
	require.Equalf(t, http.StatusOK, code, "%s", out)
	require.Contains(t, out, "until it expires")
	require.Equal(t, [][]vault.Holder{{h}}, revoked)
	require.Equal(t, []string{"box"}, v.List()[0].Excluded, "switched off under the machine's name")
	_, err = v.Refresh(context.Background(), h, 0, nil)
	require.ErrorIs(t, err, vault.ErrNotIssued)

	// Removal.
	code, _ = do(rootPhone, "DELETE", "/api/chat/accounts/acct_nope", nil, phone)
	require.Equal(t, http.StatusNotFound, code)
	code, out = do(rootPhone, "DELETE", "/api/chat/accounts/"+in.ID, nil, phone)
	require.Equalf(t, http.StatusOK, code, "%s", out)
	require.Empty(t, v.List())

	// Audited, and no token anywhere but the vault's own file.
	for _, a := range []string{"account.signin.start", "account.enroll", "account.grant", "account.revoke", "account.remove"} {
		require.Truef(t, auditedAny(f, a), "no audit entry for %s", a)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	require.NotContains(t, string(data), "SECRET", "a removed account leaves nothing behind")
}

func auditedAny(f *chatFix, action string) bool {
	entries, err := f.mem.ListAudit(f.t.Context(), store.AuditFilter{})
	require.NoError(f.t, err)
	for _, e := range entries {
		if e.Action == action && e.Outcome == "ok" && !strings.Contains(e.Target, "SECRET") {
			return true
		}
	}
	return false
}

func TestProviderAccountsOff(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	code, body, _ := f.call(rootPhone, "GET", "/api/chat/accounts", nil, "")
	require.Equal(t, http.StatusNotFound, code)
	require.Equal(t, "accounts_off", asRefusal(t, body).Code)
}

func TestHubAccountAtThreadCreation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault")
	v, err := vault.Open(dir, vault.Options{Now: func() int64 { return 1 }})
	require.NoError(t, err)
	t.Cleanup(func() { v.Close() })
	in, err := v.Enroll("root", vault.NewAccount{Driver: "codex", Kind: vault.KindSubscription, Label: "ChatGPT", RefreshToken: "R", ClientID: "oaiapp_x", OnlyGranted: true})
	require.NoError(t, err)
	_, err = v.SetGrant("root", in.ID, "box", true)
	require.NoError(t, err)
	usable := httpapi.HubAccountUsableForTest(&httpapi.AccountOptions{Vault: v})

	require.Empty(t, usable("", "claude", "box"), "the machine's own sign-in needs no account")
	require.Empty(t, usable("hub:"+in.ID, "codex", "box"))
	require.Contains(t, usable("hub:"+in.ID, "codex", "spare"), "allowed on spare")
	require.Contains(t, usable("hub:"+in.ID, "claude", "box"), "claude accounts")
	require.Contains(t, usable("hub:acct_nope", "codex", "box"), "not one of")
	require.Contains(t, usable("/home/dev/.codex", "codex", "box"), "hub:<id>")
	require.Contains(t, httpapi.HubAccountUsableForTest(nil)("hub:"+in.ID, "codex", "box"), "does not hold accounts")
}

type fakeMachineSignInSession struct {
	port      int
	openedRes runner.SignInOpened
	openedErr error
	openURL   chan string
	noOpen    bool
	cbCh      chan string
	closed    chan struct{}
	closeOnce sync.Once
}

func newFakeMachineSignInSession(port int) *fakeMachineSignInSession {
	return &fakeMachineSignInSession{
		port:      port,
		openedRes: runner.SignInOpened{Opened: true},
		openURL:   make(chan string, 1),
		cbCh:      make(chan string, 1),
		closed:    make(chan struct{}),
	}
}

func (s *fakeMachineSignInSession) ListenPort() int { return s.port }
func (s *fakeMachineSignInSession) Open(_ context.Context, authorizeURL string, _ time.Duration, noOpen bool) (runner.SignInOpened, error) {
	s.noOpen = noOpen
	s.openURL <- authorizeURL
	return s.openedRes, s.openedErr
}
func (s *fakeMachineSignInSession) Wait(ctx context.Context) (string, error) {
	select {
	case cb := <-s.cbCh:
		return cb, nil
	case <-s.closed:
		return "", context.Canceled
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
func (s *fakeMachineSignInSession) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

func TestMachineSignIn(t *testing.T) {
	var clock func() time.Time
	now := func() time.Time { return clock() }
	open := newFakeOpenAI(t, now)
	dir := filepath.Join(t.TempDir(), "vault")
	v, err := vault.Open(dir, vault.Options{Now: func() int64 { return now().UnixMilli() }})
	require.NoError(t, err)
	t.Cleanup(func() { v.Close() })

	var nextSess *fakeMachineSignInSession
	opts := &httpapi.AccountOptions{
		Vault: v,
		ChatGPT: &chatgpt.Client{
			HTTP: open.srv.Client(), Now: now, HostID: "0b7a1e9c-0000-4000-8000-000000000002", AgentName: "Papaya",
			Endpoints: chatgpt.Endpoints{Authorize: "https://auth.example/authorize", Token: open.srv.URL + "/token", Revoke: open.srv.URL + "/revoke", JWKS: open.srv.URL + "/jwks"},
		},
		BeginMachineSignIn: func(_ context.Context, _ runner.Target) (httpapi.MachineSignInSession, error) {
			return nextSess, nil
		},
	}
	f := newChatFix(t, fixOpts{providerAccounts: opts})
	clock = f.clock.Now
	phone := f.bootstrap()

	do := func(id ident, method, path string, body any, cookie string) (int, string) {
		code, out, _ := f.call(id, method, path, body, cookie)
		return code, string(out)
	}

	// 1. Happy path: start on "box", runner returns callback, poll returns enrolled account with NO grants.
	sess := newFakeMachineSignInSession(54321)
	nextSess = sess
	code, out := do(rootPhone, "POST", "/api/chat/accounts/signin", map[string]string{
		"driver": "codex", "label": "One-tap ChatGPT", "machine": "box",
	}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", out)
	var started struct {
		Attempt   string `json:"attempt"`
		Mode      string `json:"mode"`
		Machine   string `json:"machine"`
		ExpiresAt int64  `json:"expiresAt"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &started))
	require.Equal(t, "machine", started.Mode)
	require.Equal(t, "box", started.Machine)
	require.NotEmpty(t, started.Attempt)

	// Poll while waiting.
	code, out = do(rootPhone, "GET", "/api/chat/accounts/signin/"+started.Attempt, nil, phone)
	require.Equalf(t, http.StatusOK, code, "%s", out)
	require.Contains(t, out, `"status":"waiting"`)

	// Another device cannot poll it.
	other := ident{root, "nRootLaptop", "rootlaptop"}
	code, _ = do(other, "GET", "/api/chat/accounts/signin/"+started.Attempt, nil, phone)
	require.NotEqual(t, http.StatusOK, code)

	// Simulate OpenAI callback hitting the runner's loopback listener.
	authURL := <-sess.openURL
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	q := u.Query()
	require.Equal(t, "http://127.0.0.1:54321/auth/callback", q.Get("redirect_uri"))
	open.nonce = q.Get("nonce")
	sess.cbCh <- q.Get("redirect_uri") + "?" + url.Values{"state": {q.Get("state")}, "code": {"CODE1"}, "client_id": {"oaiapp_x"}}.Encode()

	// Poll until done.
	var polled struct {
		Status  string      `json:"status"`
		Account *vault.Info `json:"account"`
	}
	require.Eventually(t, func() bool {
		code, out = do(rootPhone, "GET", "/api/chat/accounts/signin/"+started.Attempt, nil, phone)
		if code != http.StatusOK {
			return false
		}
		_ = json.Unmarshal([]byte(out), &polled)
		return polled.Status == "done"
	}, 3*time.Second, 20*time.Millisecond)
	require.NotNil(t, polled.Account)
	require.Equal(t, "One-tap ChatGPT", polled.Account.Label)
	require.True(t, polled.Account.AllMachines, "a new account is pooled for every team machine by default")
	require.Empty(t, polled.Account.Excluded)
	require.NotContains(t, out, "SECRET")

	// GET /api/chat/accounts remembers the last machine used for sign-in.
	code, out = do(rootPhone, "GET", "/api/chat/accounts", nil, phone)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, out, `"lastMachine":"box"`)

	// 2. macOS no GUI session -> "nobody is logged in on box".
	sessNoGUI := newFakeMachineSignInSession(54322)
	sessNoGUI.openedRes = runner.SignInOpened{Opened: false, Reason: runner.SignInReasonNoGUISession, Error: "open failed"}
	nextSess = sessNoGUI
	code, out = do(rootPhone, "POST", "/api/chat/accounts/signin", map[string]string{
		"driver": "codex", "label": "No GUI", "machine": "box",
	}, phone)
	require.Equal(t, http.StatusConflict, code, out)
	require.Equal(t, "no_gui_session", asRefusal(t, []byte(out)).Code)
	require.Contains(t, out, "nobody is logged in on box")
	<-sessNoGUI.closed

	// 3. Cancel closes remote listener immediately.
	sessCancel := newFakeMachineSignInSession(54323)
	nextSess = sessCancel
	code, out = do(rootPhone, "POST", "/api/chat/accounts/signin", map[string]string{
		"driver": "codex", "label": "Cancel me", "machine": "box",
	}, phone)
	require.Equal(t, http.StatusOK, code, out)
	var started2 struct{ Attempt string }
	require.NoError(t, json.Unmarshal([]byte(out), &started2))
	code, _ = do(rootPhone, "DELETE", "/api/chat/accounts/signin/"+started2.Attempt, nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	select {
	case <-sessCancel.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not close remote sign-in session")
	}

	// 4. Operator handler: add, poll, list, remove — audited as operator.
	opSrv := f.operatorServer()
	opDo := func(method, path string, body string) (int, string) {
		var r *http.Request
		var err error
		if body != "" {
			r, err = http.NewRequest(method, opSrv.URL+path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		} else {
			r, err = http.NewRequest(method, opSrv.URL+path, nil)
		}
		require.NoError(t, err)
		resp, err := opSrv.Client().Do(r)
		require.NoError(t, err)
		defer resp.Body.Close()
		var buf strings.Builder
		b := make([]byte, 4096)
		for {
			n, rerr := resp.Body.Read(b)
			buf.Write(b[:n])
			if rerr != nil {
				break
			}
		}
		return resp.StatusCode, buf.String()
	}

	sessOp := newFakeMachineSignInSession(54324)
	nextSess = sessOp
	code, out = opDo("POST", "/operator/accounts/signin", `{"driver":"codex","label":"Agent ChatGPT","machine":"box","noOpen":true}`)
	require.Equal(t, http.StatusOK, code, out)
	var opStarted struct {
		Attempt string `json:"attempt"`
		URL     string `json:"url"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &opStarted))
	require.True(t, strings.HasPrefix(opStarted.URL, "https://auth.example/authorize?"), "noOpen must return authorize URL")
	require.True(t, sessOp.noOpen)

	authURL2 := <-sessOp.openURL
	u2, err := url.Parse(authURL2)
	require.NoError(t, err)
	q2 := u2.Query()
	open.nonce = q2.Get("nonce")
	sessOp.cbCh <- q2.Get("redirect_uri") + "?" + url.Values{"state": {q2.Get("state")}, "code": {"CODE2"}, "client_id": {"oaiapp_x"}}.Encode()

	var opPolled struct {
		Status  string      `json:"status"`
		Account *vault.Info `json:"account"`
	}
	require.Eventually(t, func() bool {
		code, out = opDo("GET", "/operator/accounts/signin/"+opStarted.Attempt, "")
		if code != http.StatusOK {
			return false
		}
		_ = json.Unmarshal([]byte(out), &opPolled)
		return opPolled.Status == "done"
	}, 3*time.Second, 20*time.Millisecond)
	require.NotNil(t, opPolled.Account)
	require.True(t, opPolled.Account.AllMachines)

	code, out = opDo("GET", "/operator/accounts", "")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, out, opPolled.Account.ID)
	require.NotContains(t, out, "SECRET")

	code, out = opDo("DELETE", "/operator/accounts/"+opPolled.Account.ID, "")
	require.Equal(t, http.StatusOK, code, out)

	entries, err := f.mem.ListAudit(t.Context(), store.AuditFilter{})
	require.NoError(t, err)
	sawOpEnroll, sawOpRemove := false, false
	for _, e := range entries {
		if e.Actor == "operator" && e.Role == "operator" && e.Action == "account.enroll" && e.Target == opPolled.Account.ID {
			sawOpEnroll = true
		}
		if e.Actor == "operator" && e.Role == "operator" && e.Action == "account.remove" && e.Target == opPolled.Account.ID {
			sawOpRemove = true
		}
	}
	require.True(t, sawOpEnroll, "operator enroll must be audited")
	require.True(t, sawOpRemove, "operator remove must be audited")
}

func TestAccountsTokenRoute(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault")
	v, err := vault.Open(dir, vault.Options{Now: func() int64 { return time.Now().UnixMilli() }})
	require.NoError(t, err)
	t.Cleanup(func() { v.Close() })
	f := newChatFix(t, fixOpts{providerAccounts: &httpapi.AccountOptions{Vault: v}})
	phone := f.bootstrap()

	do := func(id ident, method, path string, body any, cookie string) (int, string) {
		code, out, _ := f.call(id, method, path, body, cookie)
		return code, string(out)
	}

	const secret = "sk-ant-oat01-SECRET-TOKEN-VALUE-1234567890"
	good := map[string]string{"driver": "claude", "label": "Claude 1", "token": secret}

	// Only admin + enrolled approver with active session.
	for name, c := range map[string]struct {
		id     ident
		cookie string
	}{
		"a member":                       {alicePhone, ""},
		"a worker":                       {rootBox, ""},
		"a worker with the phone cookie": {rootBox, phone},
		"the phone without a session":    {rootPhone, ""},
	} {
		code, out := do(c.id, "POST", "/api/chat/accounts/token", good, c.cookie)
		require.Equalf(t, http.StatusForbidden, code, "%s: %s", name, out)
		require.NotContains(t, out, secret)
	}

	// Bad driver refused.
	code, out := do(rootPhone, "POST", "/api/chat/accounts/token", map[string]string{"driver": "codex", "label": "X", "token": secret}, phone)
	require.Equal(t, http.StatusBadRequest, code, out)
	require.NotContains(t, out, secret)

	// Bad token shape refused and never echoed.
	const badTok = "not-a-claude-setup-token-SECRET99"
	code, out = do(rootPhone, "POST", "/api/chat/accounts/token", map[string]string{"driver": "claude", "label": "Claude 1", "token": badTok}, phone)
	require.Equal(t, http.StatusBadRequest, code, out)
	require.NotContains(t, out, badTok)
	require.Contains(t, out, "sk-ant-oat01-")

	// Valid Claude setup token enrolled, never echoed or returned in list.
	code, out = do(rootPhone, "POST", "/api/chat/accounts/token", good, phone)
	require.Equal(t, http.StatusOK, code, out)
	require.NotContains(t, out, secret)
	var in vault.Info
	require.NoError(t, json.Unmarshal([]byte(out), &in))
	require.Equal(t, "claude", in.Driver)
	require.Equal(t, "Claude 1", in.Label)
	require.True(t, in.AllMachines)

	code, out = do(rootPhone, "GET", "/api/chat/accounts", nil, phone)
	require.Equal(t, http.StatusOK, code, out)
	require.Contains(t, out, in.ID)
	require.NotContains(t, out, secret)

	// Inline rename via PATCH works on the newly added Claude account.
	code, out = do(rootPhone, "PATCH", "/api/chat/accounts/"+in.ID, map[string]string{"label": "Claude Work"}, phone)
	require.Equal(t, http.StatusOK, code, out)
	require.Contains(t, out, "Claude Work")
	require.NotContains(t, out, secret)

	// Audited without leaking the token.
	entries, err := f.mem.ListAudit(t.Context(), store.AuditFilter{})
	require.NoError(t, err)
	sawEnroll := false
	for _, e := range entries {
		require.NotContains(t, e.Target, secret)
		if e.Action == "account.enroll" && e.Target == in.ID {
			sawEnroll = true
		}
	}
	require.True(t, sawEnroll)
}
