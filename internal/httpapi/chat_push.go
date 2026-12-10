package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/webpush"
)

// Phone notifications (Web Push). A person turns them on in Settings >
// Machines on each browser they want told; the browser's subscription is
// kept per login (store.PushSubscription), and Notify sends to all of a
// login's browsers. What is worth a notification is decided elsewhere; this
// is the transport.

// refusalPushOff: the hub has no push key (ChatOptions.Push is nil).
const refusalPushOff = "push_off"

// ErrPushOff: Notify was called on a hub without push.
var ErrPushOff = errors.New("push notifications are not set up on this hub")

// Notification is one message to a person's browsers.
type Notification struct {
	// Title and Body are what the notification shows.
	Title, Body string
	// URL is the page to open when it is tapped: a path within Papaya, such
	// as ThreadURL(id). Anything else opens Papaya's front page.
	URL string
	// Tag collapses repeats: a new notification with the tag of one still
	// shown replaces it rather than stacking.
	Tag string
}

// ThreadURL is the path that opens thread id in the web app.
func ThreadURL(id string) string { return "/?thread=" + url.QueryEscape(id) }

// The longest title and body sent: a lock screen shows a few lines, and the
// whole message must fit in one push (webpush.MaxPayload).
const (
	maxPushTitle = 120
	maxPushBody  = 600
	maxPushTag   = 64
	maxPushLabel = 64
	// pushSendTimeout bounds one post to a push service.
	pushSendTimeout = 15 * time.Second
)

// Notify sends n to every browser login turned notifications on in, and
// reports how many push services took it. A subscription its push service
// no longer knows is deleted. Failures are logged by push service host
// only (never the endpoint or keys) and returned joined; a login with no
// subscriptions is 0 and no error.
func (c *Chat) Notify(ctx context.Context, login string, n Notification) (int, error) {
	if c == nil || c.opts.Push == nil || c.opts.Store == nil {
		return 0, ErrPushOff
	}
	subs, err := c.opts.Store.ListPushSubscriptions(ctx, login)
	if err != nil {
		return 0, fmt.Errorf("push subscriptions: %w", err)
	}
	if len(subs) == 0 {
		c.notePushFailure(login, "no device has notifications turned on")
		return 0, nil
	}
	payload, err := json.Marshal(pushPayload(n))
	if err != nil {
		return 0, err
	}
	sent := 0
	var errs []error
	for _, s := range subs {
		sctx, cancel := context.WithTimeout(ctx, pushSendTimeout)
		err := c.opts.Push.Send(sctx, webpush.Subscription{Endpoint: s.Endpoint, P256dh: s.P256dh, Auth: s.Auth}, payload)
		cancel()
		switch {
		case err == nil:
			sent++
		case errors.Is(err, webpush.ErrGone):
			if derr := c.opts.Store.DeletePushSubscription(context.WithoutCancel(ctx), login, s.Endpoint); derr != nil {
				log.Printf("chat: push: forgetting a gone subscription of %s on %s: %v", login, endpointHost(s.Endpoint), derr)
			} else {
				log.Printf("chat: push: %s no longer knows a subscription of %s (%s); forgotten", endpointHost(s.Endpoint), login, s.Label)
			}
		default:
			log.Printf("chat: push to %s (%s): %v", login, s.Label, err)
			errs = append(errs, err)
		}
	}
	if sent == 0 && len(errs) > 0 {
		c.notePushFailure(login, "the phone's notification service refused it")
	} else if sent > 0 {
		c.clearPushFailure(login)
	}
	return sent, errors.Join(errs...)
}

// pushFailure is the last notification that reached none of a person's
// devices, shown on their page (GET /api/chat/push) so a silent failure is
// obvious (Alex, 2026-12-10). Memory only: a restart forgets it.
type pushFailure struct {
	At     int64  `json:"at"`
	Reason string `json:"reason"`
}

func (c *Chat) notePushFailure(login, reason string) {
	c.pushFailMu.Lock()
	defer c.pushFailMu.Unlock()
	if c.pushFail == nil {
		c.pushFail = map[string]pushFailure{}
	}
	c.pushFail[login] = pushFailure{At: c.now().UnixMilli(), Reason: reason}
}

func (c *Chat) clearPushFailure(login string) {
	c.pushFailMu.Lock()
	defer c.pushFailMu.Unlock()
	delete(c.pushFail, login)
}

func (c *Chat) lastPushFailure(login string) *pushFailure {
	c.pushFailMu.Lock()
	defer c.pushFailMu.Unlock()
	if f, ok := c.pushFail[login]; ok {
		return &f
	}
	return nil
}

// pushPayload is what the service worker reads (web/public/sw.js).
func pushPayload(n Notification) map[string]string {
	u := n.URL
	// A path on this origin only: not a scheme, not //host, not a backslash
	// a browser would read as a slash.
	if !strings.HasPrefix(u, "/") || strings.HasPrefix(u, "//") || strings.ContainsAny(u, "\\\r\n") {
		u = "/"
	}
	title := clipPush(n.Title, maxPushTitle)
	if title == "" {
		title = "Papaya"
	}
	return map[string]string{"title": title, "body": clipPush(n.Body, maxPushBody), "url": u, "tag": clipPush(n.Tag, maxPushTag)}
}

// clipPush cuts s to at most n runes, on a rune boundary, with an ellipsis.
func clipPush(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// endpointHost is the push service of an endpoint, the most a log line
// says about it: the path is the browser's capability.
func endpointHost(ep string) string {
	if u, err := url.Parse(ep); err == nil && u.Host != "" {
		return u.Host
	}
	return "a push service"
}

// pushCaller is the login of a push route's caller, or a refusal written:
// push off, no tailnet login, or a teammate removed from the team.
func (s *Server) pushCaller(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.chat == nil || s.chat.opts.Push == nil || s.chat.opts.Store == nil {
		writeRefusal(w, http.StatusNotFound, refusalPushOff, "phone notifications are not set up on this hub")
		return "", false
	}
	f, ok := factsOf(r)
	if !ok || f.login == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return "", false
	}
	if _, err := s.scopeFor(f); err != nil {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return "", false
	}
	return f.login, true
}

// PushView answers GET /api/chat/push.
type PushView struct {
	// PublicKey is the hub's VAPID key, the browser's applicationServerKey.
	PublicKey string `json:"publicKey"`
	// Subscribed: the endpoint the browser asked about is one of the
	// caller's subscriptions.
	Subscribed bool `json:"subscribed"`
	// Count is how many browsers the caller has notifications on in.
	Count int `json:"count"`
	// LastFailure is the last notification that reached none of them.
	LastFailure *pushFailure `json:"lastFailure,omitempty"`
	// Login is whose devices these are: the page keeps what was dismissed
	// per person, so people sharing a browser do not share it.
	Login string `json:"login"`
}

// getPush is GET /api/chat/push[?endpoint=...]: the key a browser
// subscribes with, and whether this browser (its endpoint) is subscribed.
func (s *Server) getPush(w http.ResponseWriter, r *http.Request) {
	login, ok := s.pushCaller(w, r)
	if !ok {
		return
	}
	subs, err := s.chat.opts.Store.ListPushSubscriptions(r.Context(), login)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the subscriptions")
		return
	}
	v := PushView{PublicKey: s.chat.opts.Push.PublicKey(), Count: len(subs), LastFailure: s.chat.lastPushFailure(login), Login: login}
	w.Header().Set("Cache-Control", "private, no-store") // one person's, never cached
	if ep := r.URL.Query().Get("endpoint"); ep != "" {
		for _, sub := range subs {
			if sub.Endpoint == ep {
				v.Subscribed = true
			}
		}
	}
	writeJSON(w, http.StatusOK, v)
}

type pushBody struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	Label string `json:"label"`
	// TZ is the browser's IANA time zone, for the morning brief
	// (chat_brief.go); optional.
	TZ string `json:"tz"`
}

func readPushBody(w http.ResponseWriter, r *http.Request) (pushBody, bool) {
	var b pushBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	if err := dec.Decode(&b); err != nil {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, "malformed request")
		return b, false
	}
	return b, true
}

// putPush is PUT /api/chat/push {endpoint, keys: {p256dh, auth}, label}:
// this browser takes the caller's notifications. Same origin only.
func (s *Server) putPush(w http.ResponseWriter, r *http.Request) {
	login, ok := s.pushCaller(w, r)
	if !ok {
		return
	}
	b, ok := readPushBody(w, r)
	if !ok {
		return
	}
	if err := webpush.ValidEndpoint(b.Endpoint); err != nil {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, err.Error())
		return
	}
	if err := webpush.ValidKeys(b.Keys.P256dh, b.Keys.Auth); err != nil {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, err.Error())
		return
	}
	sub := store.PushSubscription{
		Login: login, Endpoint: b.Endpoint, P256dh: b.Keys.P256dh, Auth: b.Keys.Auth,
		Label: pushLabel(b.Label), CreatedAt: s.chat.opts.Now().UnixMilli(), TZ: pushZone(b.TZ),
	}
	if err := s.chat.opts.Store.PutPushSubscription(r.Context(), sub); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save the subscription")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// pushLabel keeps a label short and printable; it is shown back to the
// person and logged.
func pushLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if s = clipPush(s, maxPushLabel); s == "" {
		s = "a browser"
	}
	return s
}

// pushZone is tz when it is a time zone this hub knows, else "" (the hub's
// own zone is used then): a browser's word is not trusted further.
func pushZone(tz string) string {
	tz = strings.TrimSpace(tz)
	if tz == "" || len(tz) > 64 || strings.EqualFold(tz, "local") {
		return ""
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return ""
	}
	return tz
}

// deletePush is DELETE /api/chat/push {endpoint}: this browser no longer
// takes the caller's notifications. Same origin only.
func (s *Server) deletePush(w http.ResponseWriter, r *http.Request) {
	login, ok := s.pushCaller(w, r)
	if !ok {
		return
	}
	b, ok := readPushBody(w, r)
	if !ok {
		return
	}
	if b.Endpoint == "" {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, "no endpoint")
		return
	}
	if err := s.chat.opts.Store.DeletePushSubscription(r.Context(), login, b.Endpoint); err != nil {
		writeError(w, http.StatusInternalServerError, "could not remove the subscription")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// testPush is POST /api/chat/push/test: a notification to every browser of
// the caller, so they can see it works. Answers {sent}; 502 when none of
// them took it.
func (s *Server) testPush(w http.ResponseWriter, r *http.Request) {
	login, ok := s.pushCaller(w, r)
	if !ok {
		return
	}
	sent, err := s.chat.Notify(r.Context(), login, Notification{
		Title: "Papaya",
		Body:  "Notifications work. Papaya will tell you here when an agent needs you.",
		URL:   "/",
		Tag:   "papaya-test",
	})
	if err != nil && sent == 0 {
		writeError(w, http.StatusBadGateway, "the push service did not take it; try turning notifications off and on again")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"sent": sent})
}
