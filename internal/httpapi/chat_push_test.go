package httpapi_test

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/webpush"
)

// fakePushService answers like a push service by path: /ok… takes the
// message, /gone… no longer knows the subscription, anything else fails.
type fakePushService struct {
	srv  *httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func newFakePushService(t *testing.T) *fakePushService {
	p := &fakePushService{hits: map[string]int{}}
	p.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.hits[r.URL.Path]++
		p.mu.Unlock()
		switch {
		case r.Header.Get("Content-Encoding") != "aes128gcm" || !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t="):
			w.WriteHeader(http.StatusBadRequest)
		case strings.HasPrefix(r.URL.Path, "/ok"):
			w.WriteHeader(http.StatusCreated)
		case strings.HasPrefix(r.URL.Path, "/gone"):
			w.WriteHeader(http.StatusGone)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakePushService) hitsOf(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits[path]
}

// pushFix is a chat fixture with phone notifications on, posting to svc.
func pushFix(t *testing.T) (*chatFix, *fakePushService, *webpush.Pusher) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	pusher, err := webpush.New(key)
	require.NoError(t, err)
	svc := newFakePushService(t)
	pusher.Client = svc.srv.Client()
	f := newChatFix(t, fixOpts{extra: func(o *httpapi.ChatOptions) { o.Push = pusher }})
	return f, svc, pusher
}

// receiverKeys are a browser's subscription keys.
func receiverKeys(t *testing.T) (p256dh, auth string) {
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	require.NoError(t, err)
	a := make([]byte, 16)
	rand.Read(a)
	return base64.RawURLEncoding.EncodeToString(ua.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(a)
}

func TestPushOffWithoutAKey(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	code, body, _ := f.call(rootPhone, http.MethodGet, "/api/chat/push", nil, "")
	require.Equal(t, http.StatusNotFound, code)
	require.Contains(t, string(body), `"push_off"`)
	_, err := f.chat.Notify(context.Background(), root, httpapi.Notification{Title: "x"})
	require.ErrorIs(t, err, httpapi.ErrPushOff)
}

func TestPushSubscribeAndUnsubscribe(t *testing.T) {
	f, _, pusher := pushFix(t)
	const ep = "https://web.push.apple.com/QK1-alice-phone"
	p256dh, auth := receiverKeys(t)
	sub := map[string]any{"endpoint": ep, "keys": map[string]string{"p256dh": p256dh, "auth": auth}, "label": "Safari on iPhone"}

	view := func(id ident) httpapi.PushView {
		t.Helper()
		code, body, _ := f.call(id, http.MethodGet, "/api/chat/push?endpoint="+ep, nil, "")
		require.Equal(t, http.StatusOK, code, string(body))
		var v httpapi.PushView
		require.NoError(t, json.Unmarshal(body, &v))
		return v
	}
	v := view(alicePhone)
	require.Equal(t, pusher.PublicKey(), v.PublicKey)
	require.False(t, v.Subscribed)

	// Mutations need the page's Origin.
	code, _, _ := f.callOrigin(alicePhone, http.MethodPut, "/api/chat/push", sub, "", false)
	require.Equal(t, http.StatusForbidden, code)
	code, body, _ := f.call(alicePhone, http.MethodPut, "/api/chat/push", sub, "")
	require.Equal(t, http.StatusNoContent, code, string(body))
	v = view(alicePhone)
	require.True(t, v.Subscribed)
	require.Equal(t, 1, v.Count)
	got, err := f.mem.ListPushSubscriptions(context.Background(), alice)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "Safari on iPhone", got[0].Label)

	// Another person neither sees it nor removes it.
	require.False(t, view(bobPhone).Subscribed)
	code, _, _ = f.call(bobPhone, http.MethodDelete, "/api/chat/push", map[string]string{"endpoint": ep}, "")
	require.Equal(t, http.StatusNoContent, code)
	require.True(t, view(alicePhone).Subscribed)

	code, _, _ = f.call(alicePhone, http.MethodDelete, "/api/chat/push", map[string]string{"endpoint": ep}, "")
	require.Equal(t, http.StatusNoContent, code)
	require.False(t, view(alicePhone).Subscribed)
}

func TestPushRefusesWhatIsNotASubscription(t *testing.T) {
	f, _, _ := pushFix(t)
	p256dh, auth := receiverKeys(t)
	for name, sub := range map[string]map[string]any{
		"not a push service": {"endpoint": "https://evil.example/x", "keys": map[string]string{"p256dh": p256dh, "auth": auth}},
		"an address inside":  {"endpoint": "https://10.0.0.1/x", "keys": map[string]string{"p256dh": p256dh, "auth": auth}},
		"plain http":         {"endpoint": "http://fcm.googleapis.com/fcm/send/x", "keys": map[string]string{"p256dh": p256dh, "auth": auth}},
		"bad key":            {"endpoint": "https://fcm.googleapis.com/fcm/send/x", "keys": map[string]string{"p256dh": "AAAA", "auth": auth}},
		"bad auth":           {"endpoint": "https://fcm.googleapis.com/fcm/send/x", "keys": map[string]string{"p256dh": p256dh, "auth": "AAAA"}},
	} {
		code, body, _ := f.call(rootPhone, http.MethodPut, "/api/chat/push", sub, "")
		require.Equal(t, http.StatusBadRequest, code, "%s: %s", name, body)
	}
	got, err := f.mem.ListPushSubscriptions(context.Background(), root)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestNotifySendsToEveryBrowserAndForgetsGoneOnes(t *testing.T) {
	f, svc, _ := pushFix(t)
	ctx := context.Background()
	put := func(login, path string) {
		p256dh, auth := receiverKeys(t)
		require.NoError(t, f.mem.PutPushSubscription(ctx, store.PushSubscription{Login: login, Endpoint: svc.srv.URL + path, P256dh: p256dh, Auth: auth, Label: path}))
	}
	put(alice, "/ok-phone")
	put(alice, "/ok-laptop")
	put(alice, "/gone-old")
	put(alice, "/broken")
	put(bob, "/ok-bob")

	sent, err := f.chat.Notify(ctx, alice, httpapi.Notification{Title: "box needs you", Body: "Allow Bash?", URL: httpapi.ThreadURL("th-1"), Tag: "th-1"})
	require.Equal(t, 2, sent)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "/broken")
	require.Equal(t, 1, svc.hitsOf("/ok-phone"))
	require.Equal(t, 1, svc.hitsOf("/ok-laptop"))
	require.Equal(t, 0, svc.hitsOf("/ok-bob"))

	left, err := f.mem.ListPushSubscriptions(ctx, alice)
	require.NoError(t, err)
	require.Len(t, left, 3, "the gone subscription is forgotten, the failing one kept")
	for _, s := range left {
		require.NotContains(t, s.Endpoint, "/gone")
	}

	// The test button: the same, for the caller's own browsers.
	code, body, _ := f.call(alicePhone, http.MethodPost, "/api/chat/push/test", nil, "")
	require.Equal(t, http.StatusOK, code, string(body))
	require.JSONEq(t, `{"sent":2}`, string(body))
	require.Equal(t, 2, svc.hitsOf("/ok-phone"))
	require.Equal(t, 0, svc.hitsOf("/ok-bob"))

	// Nobody subscribed: nothing sent, no error.
	sent, err = f.chat.Notify(ctx, root, httpapi.Notification{Title: "x"})
	require.NoError(t, err)
	require.Zero(t, sent)
}

func TestThreadURL(t *testing.T) {
	require.Equal(t, "/?thread=th-0001", httpapi.ThreadURL("th-0001"))
	require.Equal(t, "/?thread=a%26b", httpapi.ThreadURL("a&b"))
}

// A notification that reached no device shows on the person's page.
func TestANotificationThatReachedNobodyShows(t *testing.T) {
	f, _, _ := pushFix(t)
	sent, err := f.chat.Notify(context.Background(), alice, httpapi.Notification{Title: "Conductor", Body: "Colibri is stuck"})
	require.NoError(t, err)
	require.Zero(t, sent)
	code, body, _ := f.call(alicePhone, http.MethodGet, "/api/chat/push", nil, "")
	require.Equal(t, http.StatusOK, code, string(body))
	var v httpapi.PushView
	require.NoError(t, json.Unmarshal(body, &v))
	require.NotNil(t, v.LastFailure)
	require.Contains(t, string(body), "no device has notifications turned on")
	code, body, _ = f.call(rootPhone, http.MethodGet, "/api/chat/push", nil, "")
	require.Equal(t, http.StatusOK, code)
	require.NotContains(t, string(body), "lastFailure", "another person's failure is not theirs")
}

// A script on the person's machine pushes to their own devices only
// (POST /api/notify, like curl: no browser Origin), with a tag of its own,
// and at most notifyPerHour an hour.
func TestScriptNotify(t *testing.T) {
	f, svc, _ := pushFix(t)
	ctx := context.Background()
	p256dh, auth := receiverKeys(t)
	require.NoError(t, f.mem.PutPushSubscription(ctx, store.PushSubscription{Login: alice, Endpoint: svc.srv.URL + "/ok-phone", P256dh: p256dh, Auth: auth, Label: "phone"}))
	p2, a2 := receiverKeys(t)
	require.NoError(t, f.mem.PutPushSubscription(ctx, store.PushSubscription{Login: bob, Endpoint: svc.srv.URL + "/ok-bob", P256dh: p2, Auth: a2, Label: "bob"}))

	code, body, _ := f.callOrigin(alicePhone, http.MethodPost, "/api/notify", map[string]any{"title": "polycopy", "body": "TEST: paper recorder stopped", "tag": "polycopy-paper"}, "", false)
	require.Equal(t, http.StatusOK, code, string(body))
	require.JSONEq(t, `{"sent":1}`, string(body))
	require.Equal(t, 1, svc.hitsOf("/ok-phone"))
	require.Equal(t, 0, svc.hitsOf("/ok-bob"))

	code, _, _ = f.callOrigin(alicePhone, http.MethodPost, "/api/notify", map[string]any{"title": "x"}, "", false)
	require.Equal(t, http.StatusBadRequest, code, "a body is required")
	code, _, _ = f.callOrigin(alicePhone, http.MethodPost, "/api/notify", map[string]any{"body": "x", "to": "bob"}, "", false)
	require.Equal(t, http.StatusBadRequest, code, "no other fields (no recipient)")

	for i := 1; i < 30; i++ {
		code, _, _ = f.callOrigin(alicePhone, http.MethodPost, "/api/notify", map[string]any{"body": "again"}, "", false)
		require.Equal(t, http.StatusOK, code)
	}
	code, _, _ = f.callOrigin(alicePhone, http.MethodPost, "/api/notify", map[string]any{"body": "one too many"}, "", false)
	require.Equal(t, http.StatusTooManyRequests, code)
}
